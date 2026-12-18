package io.github.ked33.stillwind;

import android.app.Notification;
import android.app.NotificationManager;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.net.VpnService;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import org.json.JSONObject;
import java.io.ByteArrayOutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.InetAddress;
import java.math.BigInteger;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.io.File;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.Locale;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;

/** Owns Android network observation and low-frequency foreground information. */
final class AndroidVpnRuntime implements AutoCloseable {
    private final StillwindVpnService service;
    private final ConnectivityManager connectivity;
    private final ScheduledExecutorService worker=Executors.newSingleThreadScheduledExecutor();
    private final Handler main=new Handler(Looper.getMainLooper());
    private final HashMap<Network,LinkProperties> networks=new HashMap<>();
    private final ConnectivityManager.NetworkCallback callback;
    private final BroadcastReceiver screen;
    private volatile boolean closed,interactive=true;
    private volatile String controller="",secret="";
    private volatile boolean followSystemDNS;
    private ScheduledFuture<?> tick;
    private long uploaded,downloaded,lastTime;

    AndroidVpnRuntime(StillwindVpnService service) {
        this.service=service;
        connectivity=service.getSystemService(ConnectivityManager.class);
        PowerManager power=service.getSystemService(PowerManager.class);
        interactive=power==null||power.isInteractive();
        callback=new ConnectivityManager.NetworkCallback(){
            @Override public void onAvailable(Network network){synchronized(networks){networks.put(network,new LinkProperties());}changed();}
            @Override public void onLost(Network network){synchronized(networks){networks.remove(network);}changed();}
            @Override public void onLinkPropertiesChanged(Network network,LinkProperties properties){synchronized(networks){networks.put(network,new LinkProperties(properties));}changed();}
        };
        screen=new BroadcastReceiver(){@Override public void onReceive(Context context,Intent intent){interactive=Intent.ACTION_SCREEN_ON.equals(intent.getAction());schedule(0);}};
        try{connectivity.registerNetworkCallback(new NetworkRequest.Builder().addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET).addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build(),callback);}catch(RuntimeException error){android.util.Log.w("StillwindVpn","Network observation unavailable");}
        try{IntentFilter filter=new IntentFilter(Intent.ACTION_SCREEN_ON);filter.addAction(Intent.ACTION_SCREEN_OFF);service.registerReceiver(screen,filter);}catch(RuntimeException error){android.util.Log.w("StillwindVpn","Screen observation unavailable");}
        schedule(1);
    }

    void connected(String profile) {
        worker.execute(()->{
            try {
                JSONObject data=new JSONObject(new String(Files.readAllBytes(new File(profile+".controller.json").toPath()),StandardCharsets.UTF_8));
                String candidate=data.optString("address");
                URL parsed=new URL(candidate);
                InetAddress address=InetAddress.getByName(parsed.getHost());
                if(!parsed.getProtocol().equals("http")||!address.isLoopbackAddress()||parsed.getPort()<1||parsed.getPort()>65535)return;
                controller=candidate;secret=data.optString("secret");
                followSystemDNS=data.optBoolean("followSystemDNS",false);
                changed();schedule(0);
            }catch(Exception error){android.util.Log.w("StillwindVpn","Controller status is unavailable");}
        });
    }

    private void changed(){if(closed)return;worker.execute(()->{
        if(closed)return;
        Network best=null;int rank=Integer.MAX_VALUE;
        synchronized(networks){for(Network network:networks.keySet()){
            NetworkCapabilities caps=connectivity.getNetworkCapabilities(network);if(caps==null||caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN))continue;
            int value=caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)?0:caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)?1:caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)?2:3;
            if(!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED))value+=10;
            if(value<rank){rank=value;best=network;}
        }}
        try{service.setUnderlyingNetworks(best==null?null:new Network[]{best});}catch(RuntimeException error){android.util.Log.w("StillwindVpn","Underlying network update failed");}
        if(!controller.isEmpty())try{
            if(followSystemDNS&&best!=null){LinkProperties properties=connectivity.getLinkProperties(best);if(properties!=null&&!properties.getDnsServers().isEmpty()){
                org.json.JSONArray servers=new org.json.JSONArray();for(InetAddress dns:properties.getDnsServers())servers.put(dns.getHostAddress());
                request("PATCH","/configs",new JSONObject().put("dns",new JSONObject().put("nameserver",servers)).toString());
            }}
            request("POST","/cache/dns",null);
        }catch(Exception ignored){}
    });}

    private synchronized void schedule(long delay) {
        if(closed)return;
        if(tick!=null)tick.cancel(false);
        tick=worker.schedule(this::sample,delay,TimeUnit.SECONDS);
    }

    private void sample() {
        if(closed)return;
        JSONObject settings=AndroidVpnSettings.load(service);
        try{
            if(settings.optBoolean("dynamicNotification",true)&&!controller.isEmpty()){
                JSONObject data=new JSONObject(request("GET","/connections",null));
                long upload=data.optLong("uploadTotal"),download=data.optLong("downloadTotal"),now=System.nanoTime();
                double seconds=lastTime==0?0:(now-lastTime)/1e9;
                long up=seconds<=0?0:(long)(Math.max(0,upload-uploaded)/seconds),down=seconds<=0?0:(long)(Math.max(0,download-downloaded)/seconds);
                uploaded=upload;downloaded=download;lastTime=now;
                String node="";
                JSONObject proxies=new JSONObject(request("GET","/proxies",null)).optJSONObject("proxies");
                if(proxies!=null){JSONObject global=proxies.optJSONObject("GLOBAL");if(global!=null)node=global.optString("now");}
                String summary=String.format(Locale.ROOT,"↑ %d KiB/s · ↓ %d KiB/s · %.1f MiB",up/1024,down/1024,(upload+download)/1048576.0);
                final String title=node.isEmpty()?"Stillwind VPN":node;
                main.post(()->{if(!closed){Notification notification=service.notification(title,summary);service.getSystemService(NotificationManager.class).notify(1,notification);}});
            }
        }catch(Exception ignored){/* Keep the foreground notification even if the controller is temporarily busy. */}
        schedule(!interactive&&settings.optBoolean("reduceWhenScreenOff",true)?15:2);
    }

    private String request(String method,String path,String body)throws Exception {
        HttpURLConnection connection=(HttpURLConnection)new URL(controller+path).openConnection();
        connection.setConnectTimeout(1500);connection.setReadTimeout(1500);connection.setRequestMethod(method);connection.setInstanceFollowRedirects(false);
        if(!secret.isEmpty())connection.setRequestProperty("Authorization","Bearer "+secret);
        try{if(body!=null){connection.setDoOutput(true);connection.setRequestProperty("Content-Type","application/json");connection.getOutputStream().write(body.getBytes(StandardCharsets.UTF_8));}
            if(connection.getResponseCode()<200||connection.getResponseCode()>299)throw new IllegalStateException();
            ByteArrayOutputStream result=new ByteArrayOutputStream();byte[] buffer=new byte[8192];int count;
            try(java.io.InputStream input=connection.getInputStream()){while((count=input.read(buffer))>=0){result.write(buffer,0,count);if(result.size()>1048576)throw new IllegalStateException();}}
            return result.toString("UTF-8");
        }finally{connection.disconnect();}
    }

    static void routes(VpnService.Builder builder,boolean ipv6,boolean bypass)throws Exception {
        if(!bypass){builder.addRoute("0.0.0.0",0);if(ipv6)builder.addRoute("::",0);return;}
        String[] ipv4={"10.0.0.0/8","172.16.0.0/12","192.168.0.0/16","127.0.0.0/8","169.254.0.0/16","224.0.0.0/4"};
        addComplement(builder,BigInteger.ZERO,0,32,ipv4);
        if(ipv6)addComplement(builder,BigInteger.ZERO,0,128,new String[]{"fc00::/7","fe80::/10","ff00::/8"});
        builder.addRoute("172.30.0.2",32);
    }

    private static void addComplement(VpnService.Builder builder,BigInteger start,int prefix,int bits,String[] exclusions)throws Exception {
        BigInteger end=start.add(BigInteger.ONE.shiftLeft(bits-prefix)).subtract(BigInteger.ONE);boolean overlap=false;
        for(String cidr:exclusions){String[] pieces=cidr.split("/");int excludedPrefix=Integer.parseInt(pieces[1]);BigInteger low=new BigInteger(1,InetAddress.getByName(pieces[0]).getAddress());BigInteger high=low.add(BigInteger.ONE.shiftLeft(bits-excludedPrefix)).subtract(BigInteger.ONE);
            if(start.compareTo(low)>=0&&end.compareTo(high)<=0)return;
            if(start.compareTo(high)<=0&&end.compareTo(low)>=0)overlap=true;
        }
        if(!overlap){byte[] raw=start.toByteArray(),bytes=new byte[bits/8];System.arraycopy(raw,Math.max(0,raw.length-bytes.length),bytes,Math.max(0,bytes.length-raw.length),Math.min(raw.length,bytes.length));builder.addRoute(InetAddress.getByAddress(bytes),prefix);return;}
        if(prefix<bits){addComplement(builder,start,prefix+1,bits,exclusions);addComplement(builder,start.add(BigInteger.ONE.shiftLeft(bits-prefix-1)),prefix+1,bits,exclusions);}
    }

    @Override public void close(){closed=true;try{connectivity.unregisterNetworkCallback(callback);}catch(RuntimeException ignored){}try{service.unregisterReceiver(screen);}catch(RuntimeException ignored){}worker.shutdownNow();controller="";secret="";}
}
