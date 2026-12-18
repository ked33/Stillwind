package io.github.ked33.stillwind;

import android.content.Context;
import android.content.SharedPreferences;
import android.content.pm.ApplicationInfo;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.net.VpnService;
import android.os.Process;
import org.json.JSONArray;
import org.json.JSONObject;
import java.io.File;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;
import java.util.Collections;

/** Android policy is independent of downloaded profiles and is explicitly enabled. */
final class AndroidVpnSettings {
    static JSONObject load(Context context) {
        try{File file=new File(context.getFilesDir(),"Stillwind/android-vpn-settings.json");if(file.isFile()&&file.length()<=65536)return new JSONObject(new String(Files.readAllBytes(file.toPath()),StandardCharsets.UTF_8));}catch(Exception failure){android.util.Log.w("StillwindVpn","Stored Android policy could not be read");}
        try { return new JSONObject(context.getSharedPreferences("android-vpn",Context.MODE_PRIVATE).getString("settings","{}")); }
        catch (Exception failure) { return new JSONObject(); }
    }

    static String save(Context context, String text) throws Exception {
        if (text == null || text.length() > 65536) throw new IllegalArgumentException("Android VPN 设置过大");
        JSONObject value = new JSONObject(text);
        String mode = value.optString("mode","all");
        if (!mode.equals("all") && !mode.equals("allow") && !mode.equals("deny")) throw new IllegalArgumentException("请选择全部应用、白名单或黑名单");
        JSONArray input = value.optJSONArray("packages");
        if (input == null) input = new JSONArray();
        if (input.length() > 2000) throw new IllegalArgumentException("应用名单最多支持 2000 项");
        Set<String> seen = new HashSet<>();
        ArrayList<String> sorted = new ArrayList<>();
        for (int index=0; index<input.length(); index++) {
            String name = input.getString(index);
            if (!name.matches("[A-Za-z][A-Za-z0-9_]*(\\.[A-Za-z][A-Za-z0-9_]*)+") || name.length()>255 || name.equals(context.getPackageName())) throw new IllegalArgumentException("应用名单含无效包名或包含 Stillwind 自身");
            if (seen.add(name)) sorted.add(name);
        }
        if (value.optBoolean("override",false) && mode.equals("allow") && sorted.isEmpty()) throw new IllegalArgumentException("白名单至少需要一个应用");
        Collections.sort(sorted);
        value.put("mode",mode).put("packages",new JSONArray(sorted));
        for (String key : new String[]{"override","bypassPrivate","allowBypass","systemProxy","autoRestart","dynamicNotification","reduceWhenScreenOff","dnsHijacking"}) {
            if (value.has(key) && !(value.get(key) instanceof Boolean)) throw new IllegalArgumentException("VPN 开关需要布尔值");
        }
        if (value.has("ipv6") && value.get("ipv6") != JSONObject.NULL && !(value.get("ipv6") instanceof Boolean)) throw new IllegalArgumentException("IPv6 开关无效");
        File directory = new File(context.getFilesDir(),"Stillwind");
        if (!directory.isDirectory() && !directory.mkdirs()) throw new IllegalStateException("无法创建 VPN 设置目录");
        File target = new File(directory,"android-vpn-settings.json");
        File temporary = new File(directory,".android-vpn-settings.tmp");
        Files.write(temporary.toPath(), value.toString().getBytes(StandardCharsets.UTF_8));
        Files.move(temporary.toPath(),target.toPath(),java.nio.file.StandardCopyOption.REPLACE_EXISTING,java.nio.file.StandardCopyOption.ATOMIC_MOVE);
        if (!context.getSharedPreferences("android-vpn",Context.MODE_PRIVATE).edit().putString("settings",value.toString()).commit()) throw new IllegalStateException("无法保存 VPN 设置");
        return value.toString();
    }

    static String applications(Context context) throws Exception {
        PackageManager manager = context.getPackageManager();
        ArrayList<JSONObject> applications = new ArrayList<>();
        for (PackageInfo info : manager.getInstalledPackages(PackageManager.GET_PERMISSIONS)) {
            ApplicationInfo app = info.applicationInfo;
            if (app == null || info.packageName.equals(context.getPackageName())) continue;
            boolean internet = app.uid < Process.FIRST_APPLICATION_UID;
            if (info.requestedPermissions != null) for (String permission: info.requestedPermissions) if (permission.equals(android.Manifest.permission.INTERNET)) internet=true;
            if (!internet) continue;
            JSONObject item = new JSONObject().put("packageName",info.packageName).put("label",String.valueOf(app.loadLabel(manager)))
                .put("uid",app.uid).put("system",(app.flags & ApplicationInfo.FLAG_SYSTEM)!=0)
                .put("firstInstallTime",info.firstInstallTime).put("lastUpdateTime",info.lastUpdateTime);
            applications.add(item);
        }
        applications.sort((left,right)->left.optString("label").toLowerCase(Locale.ROOT).compareTo(right.optString("label").toLowerCase(Locale.ROOT)));
        return new JSONArray(applications).toString();
    }

    static void packages(Context context,VpnService.Builder builder,int originalMode,ArrayList<String> original) throws Exception {
        JSONObject policy=load(context);
        int mode=originalMode;
        ArrayList<String> selected=new ArrayList<>(original);
        if(policy.optBoolean("override",false)) {
            String type=policy.optString("mode","all");
            mode=type.equals("allow")?1:0;
            selected.clear();
            if (!type.equals("all")) {JSONArray values=policy.optJSONArray("packages");if(values!=null)for(int index=0;index<values.length();index++)selected.add(values.getString(index));}
        }
        if(mode==0)builder.addDisallowedApplication(context.getPackageName());
        int allowed=0;
        for(String name:selected) {
            if(name.equals(context.getPackageName())){if(mode==1)throw new IllegalArgumentException("白名单不能包含 Stillwind 自身");continue;}
            try {if(mode==1){builder.addAllowedApplication(name);allowed++;}else builder.addDisallowedApplication(name);}
            catch(PackageManager.NameNotFoundException missing){ /* Removed packages remain visible in the saved policy. */ }
        }
        if(mode==1&&allowed==0)throw new IllegalArgumentException("白名单没有已安装应用，VPN 未启动");
    }
}
