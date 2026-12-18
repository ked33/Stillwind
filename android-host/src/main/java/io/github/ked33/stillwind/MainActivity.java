package io.github.ked33.stillwind;

import android.app.Activity;
import android.content.Intent;
import android.os.Bundle;
import android.net.VpnService;
import dev.oneo.nsgo.NsgoView;


public final class MainActivity extends Activity {
    private static final int VPN_AUTHORIZATION = 1001;
    private NsgoView view;
    private NsgoView.HostReply vpnAuthorization;
    private NsgoView.HostReply fileReply;
    private String exportText;
    private static final int READ_FILE=1101,WRITE_FILE=1102;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        view = new NsgoView(this);
        view.setStorageDirectory(getFilesDir());
        view.handle("stillwind.apps.list",(data,reply)->{new Thread(()->{try{reply.resolve(AndroidVpnSettings.applications(this));}catch(Exception error){reply.reject("无法读取已安装应用");}},"Stillwind apps").start();});
        view.handle("stillwind.apps.get",(data,reply)->reply.resolve(AndroidVpnSettings.load(this).toString()));
        view.handle("stillwind.apps.save",(data,reply)->{try{reply.resolve(AndroidVpnSettings.save(this,data instanceof String?(String)data:""));}catch(Exception error){reply.reject(error.getMessage());}});
        view.handle("stillwind.files.pick",(data,reply)->{
            if(fileReply!=null){reply.reject("已有文件选择操作");return;}
            fileReply=reply;
            try{startActivityForResult(new Intent(Intent.ACTION_OPEN_DOCUMENT).setType("*/*").addCategory(Intent.CATEGORY_OPENABLE),READ_FILE);}catch(RuntimeException error){fileReply=null;reply.reject("无法打开系统文件选择器");}
        });
        view.handle("stillwind.files.export",(data,reply)->{
            if(fileReply!=null){reply.reject("已有文件选择操作");return;}
            try{org.json.JSONObject request=new org.json.JSONObject(data instanceof String?(String)data:"");String text=request.getString("text");if(text.getBytes(java.nio.charset.StandardCharsets.UTF_8).length>8388608)throw new IllegalArgumentException();
                fileReply=reply;exportText=text;startActivityForResult(new Intent(Intent.ACTION_CREATE_DOCUMENT).setType("application/yaml").addCategory(Intent.CATEGORY_OPENABLE).putExtra(Intent.EXTRA_TITLE,"Stillwind.yaml"),WRITE_FILE);
            }catch(Exception error){fileReply=null;exportText=null;reply.reject("无法创建配置导出文件");}
        });
        view.handle("stillwind.vpn.prepare", (data, reply) -> prepareVpn(reply));
        view.handle("stillwind.vpn.start", (data, reply) -> startVpn(reply));
        view.handle("stillwind.vpn.stop", (data, reply) -> {
            StillwindVpnService.stop(this);
            reply.resolve(true);
        });
        view.handle("stillwind.vpn.restart", (data, reply) -> {
            if (VpnService.prepare(this) != null) {
                reply.reject("请先申请 Android VPN 授权");
                return;
            }
            StillwindVpnService.restart(this);
            reply.resolve(true);
        });
        view.handle("stillwind.vpn.state", (data, reply) -> reply.resolve(StillwindVpnService.connection));
        view.handle("stillwind.import.pending", (data, reply) -> {
            android.net.Uri link = getIntent().getData();
            reply.resolve(link == null ? "" : link.toString());
            getIntent().setData(null);
        });
        view.handle("stillwind.update.install", (data, reply) -> {
            String name = data instanceof String ? (String) data : "";
            if (!name.matches("package-[A-Za-z0-9]+")) { reply.reject("更新文件名无效"); return; }
            try {
                if (!getPackageManager().canRequestPackageInstalls()) {
                    startActivity(new Intent(android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        android.net.Uri.parse("package:" + getPackageName())));
                    reply.reject("请允许安装应用后再次点击安装更新");
                    return;
                }
                android.net.Uri uri = new android.net.Uri.Builder().scheme("content")
                    .authority(getPackageName() + ".updates").appendPath(name).build();
                Intent installer = new Intent(Intent.ACTION_VIEW).setDataAndType(uri,"application/vnd.android.package-archive")
                    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
                startActivity(installer);
                reply.resolve(true);
            } catch (RuntimeException error) { reply.reject("无法打开 Android 安装器"); }
        });
        view.handle("stillwind.vpn.boot", (data, reply) -> {
            android.content.SharedPreferences prefs = getSharedPreferences("vpn", MODE_PRIVATE);
            boolean enabled = !prefs.getBoolean("boot", false);
            prefs.edit().putBoolean("boot", enabled).apply();
            reply.resolve(enabled);
        });
        view.handle("stillwind.vpn.settings", (data, reply) -> {
            try {
                startActivity(new Intent(android.provider.Settings.ACTION_VPN_SETTINGS));
                reply.resolve(true);
            } catch (RuntimeException failure) {
                reply.reject("无法打开系统 VPN 设置");
            }
        });
        setContentView(view);
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if(request==READ_FILE||request==WRITE_FILE){
            NsgoView.HostReply reply=fileReply;fileReply=null;String text=exportText;exportText=null;if(reply==null)return;
            if(result!=RESULT_OK||data==null||data.getData()==null){reply.reject("用户取消了文件选择");return;}
            android.net.Uri uri=data.getData();
            new Thread(()->{try{
                if(request==WRITE_FILE){try(java.io.OutputStream output=getContentResolver().openOutputStream(uri,"wt")){if(output==null)throw new java.io.IOException();output.write(text.getBytes(java.nio.charset.StandardCharsets.UTF_8));}reply.resolve(true);}
                else{java.io.ByteArrayOutputStream bytes=new java.io.ByteArrayOutputStream();try(java.io.InputStream input=getContentResolver().openInputStream(uri)){if(input==null)throw new java.io.IOException();byte[] buffer=new byte[8192];int count;while((count=input.read(buffer))>=0){bytes.write(buffer,0,count);if(bytes.size()>8388608)throw new java.io.IOException();}}reply.resolve(new org.json.JSONObject().put("text",bytes.toString("UTF-8")).toString());}
            }catch(Exception error){reply.reject("读写配置文件失败，请检查权限和文件大小");}},"Stillwind file").start();return;
        }
        if (request != VPN_AUTHORIZATION) {
            view.activityResult(request, result, data);
            return;
        }
        NsgoView.HostReply reply = vpnAuthorization;
        vpnAuthorization = null;
        if (reply != null) {
            reply.resolve(result == RESULT_OK);
        }
    }

    private void startVpn(NsgoView.HostReply reply) {
        if (VpnService.prepare(this) != null) {
            reply.reject("请先申请 Android VPN 授权");
            return;
        }
        Intent intent = new Intent(this, StillwindVpnService.class).setAction(StillwindVpnService.START);
        try {
            startForegroundService(intent);
            reply.resolve(true);
        } catch (RuntimeException failure) {
            reply.reject("无法启动 Android VPN 前台服务");
        }
    }

    private void prepareVpn(NsgoView.HostReply reply) {
        if (vpnAuthorization != null) {
            reply.reject("已有 VPN 授权请求在等待");
            return;
        }
        Intent authorization = VpnService.prepare(this);
        if (authorization == null) {
            reply.resolve(true);
            return;
        }
        vpnAuthorization = reply;
        try {
            startActivityForResult(authorization, VPN_AUTHORIZATION);
        } catch (RuntimeException failure) {
            vpnAuthorization = null;
            reply.reject("无法打开 Android VPN 授权");
        }
    }

    @Override
    protected void onDestroy() {
        if(fileReply!=null){fileReply.reject("Android activity 已关闭");fileReply=null;exportText=null;}
        if (vpnAuthorization != null) {
            vpnAuthorization.reject("Android activity 已关闭");
            vpnAuthorization = null;
        }
        view.stop();
        super.onDestroy();
    }
}
