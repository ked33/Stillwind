package io.github.ked33.stillwind;

import android.app.Activity;
import android.app.Instrumentation;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ApplicationInfo;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.VpnService;
import android.os.Bundle;
import android.os.Debug;
import androidx.test.platform.app.InstrumentationRegistry;
import androidx.test.runner.AndroidJUnit4;
import androidx.test.uiautomator.By;
import androidx.test.uiautomator.UiDevice;
import androidx.test.uiautomator.UiObject2;
import androidx.test.uiautomator.Until;
import java.io.File;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.ServerSocket;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.security.MessageDigest;
import java.util.Locale;
import java.util.concurrent.TimeUnit;
import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.After;
import org.junit.Assume;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import static org.junit.Assert.*;

/** Runs only against the debuggable .smoke application, never the official app. */
@RunWith(AndroidJUnit4.class)
public final class StillwindSmokeTest {
    private Instrumentation instrumentation;
    private Context target;
    private UiDevice device;
    private File data;
    private Activity activity;
    private int controllerPort;
    private long started;

    @Before public void prepare() throws Exception {
        instrumentation = InstrumentationRegistry.getInstrumentation();
        target = instrumentation.getTargetContext();
        assertTrue("Refusing official application", target.getPackageName().endsWith(".smoke"));
        assertTrue("Smoke must be debuggable", (target.getApplicationInfo().flags & ApplicationInfo.FLAG_DEBUGGABLE) != 0);
        String expected = InstrumentationRegistry.getArguments().getString("certificateSHA256", "").toLowerCase(Locale.ROOT);
        assertTrue("Signing pin argument required", expected.matches("[a-f0-9]{64}"));
        byte[] certificate = target.getPackageManager().getPackageInfo(target.getPackageName(), android.content.pm.PackageManager.GET_SIGNING_CERTIFICATES).signingInfo.getApkContentsSigners()[0].toByteArray();
        byte[] digest = MessageDigest.getInstance("SHA-256").digest(certificate);
        StringBuilder actual = new StringBuilder(); for(byte value:digest)actual.append(String.format(Locale.ROOT,"%02x",value & 255));
        assertEquals("APK signing certificate changed", expected, actual.toString());
        device = UiDevice.getInstance(instrumentation);
        data = new File(target.getFilesDir(), "Stillwind");
        assertTrue(data.isDirectory() || data.mkdirs());
        target.stopService(new Intent(target, StillwindVpnService.class));
        resetPolicy();
        started = System.nanoTime();
        try (ServerSocket socket = new ServerSocket(0)) { controllerPort = socket.getLocalPort(); }
    }

    @After public void finish() throws Exception {
        if (target != null) {
            target.stopService(new Intent(target, StillwindVpnService.class));
            resetPolicy();
        }
        if (activity != null) instrumentation.runOnMainSync(() -> activity.finish());
        Debug.MemoryInfo memory = new Debug.MemoryInfo();
        Debug.getMemoryInfo(memory);
        Bundle result = new Bundle();
        result.putLong("stillwind.elapsedMs", (System.nanoTime() - started) / 1000000);
        result.putInt("stillwind.totalPssKiB", memory.getTotalPss());
        result.putString("stillwind.package", target == null ? "" : target.getPackageName());
        if (device != null && target != null) {
            File screenshot = new File(target.getCacheDir(), "smoke-final.png");
            device.takeScreenshot(screenshot);
            result.putString("stillwind.screenshot", screenshot.getAbsolutePath());
            result.putString("stillwind.meminfo", device.executeShellCommand("dumpsys meminfo " + target.getPackageName()));
        }
        instrumentation.sendStatus(2, result);
    }

    private void write(File file, String value) throws Exception {
        assertTrue(file.getParentFile().isDirectory() || file.getParentFile().mkdirs());
        Files.write(file.toPath(), value.getBytes(StandardCharsets.UTF_8));
    }

    private void resetPolicy() throws Exception {
        assertTrue("Policy reset must stay in the isolated package", target.getPackageName().endsWith(".smoke"));
        AndroidVpnSettings.save(target, "{\"override\":false,\"mode\":\"all\",\"packages\":[],\"systemProxy\":false,\"autoRestart\":false}");
    }

    private void seedProfile(String includePackage) throws Exception {
        resetPolicy();
        File profile = new File(data, "smoke-profile.yaml");
        String packages = includePackage.isEmpty() ? "" : ", include-package: ['" + includePackage + "']";
        write(profile, "mode: direct\nlog-level: info\nmixed-port: 0\nallow-lan: false\nipv6: false\n"
            + "external-controller: 127.0.0.1:" + controllerPort + "\nsecret: smoke-local-only\n"
            + "dns: {enable: true, enhanced-mode: redir-host, nameserver: [1.1.1.1]}\n"
            + "tun: {enable: false, mtu: 1500" + packages + "}\nrules: ['MATCH,DIRECT']\n");
        JSONObject profileEntry = new JSONObject().put("ID", "smoke-profile").put("Name", "smoke-profile").put("Path", profile.getAbsolutePath());
        write(new File(data, "profile-library.json"), new JSONObject().put("Selected", 0).put("Profiles", new JSONArray().put(profileEntry)).toString());
        write(new File(data, "connection-settings.json"), "{}");
        write(new File(data, "scheduled-tasks.json"), "[]");
        write(new File(data, "native-settings.json"), "{\"Appearance\":\"system\",\"Language\":\"zh-CN\",\"RequestDirect\":true}");
    }

    private void launch() {
        Intent intent = new Intent(target, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        activity = instrumentation.startActivitySync(intent);
        instrumentation.waitForIdleSync();
        device.waitForIdle(2000);
    }

    private UiObject2 find(String label) throws Exception {
        for (int attempt = 0; attempt < 35; attempt++) {
            UiObject2 object = device.findObject(By.text(label));
            if (object == null) object = device.findObject(By.desc(label));
            if (object != null) return object;
            if(attempt==17){for(int reverse=0;reverse<18;reverse++)device.swipe(device.getDisplayWidth()/2,device.getDisplayHeight()/5,device.getDisplayWidth()/2,device.getDisplayHeight()*4/5,20);}
            device.swipe(device.getDisplayWidth()/2, device.getDisplayHeight()*4/5,
                device.getDisplayWidth()/2, device.getDisplayHeight()/5, 20);
            device.waitForIdle(300);
        }
        fail("Native accessibility control missing: " + label);
        return null;
    }

    private void click(String label) throws Exception { find(label).click(); device.waitForIdle(500); }

    private void navigate(String title) throws Exception {
        for(int i=0;i<15;i++)device.swipe(device.getDisplayWidth()/2,device.getDisplayHeight()/4,device.getDisplayWidth()/2,device.getDisplayHeight()*3/4,15);
        UiObject2 button=device.findObject(By.text(title));if(button==null)button=device.findObject(By.desc(title));
        assertNotNull("Native navigation missing: "+title,button);button.click();device.waitForIdle(500);
    }

    private void authorizeVpn() throws Exception {
        Intent consent = VpnService.prepare(target);
        if (consent == null) return;
        consent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        instrumentation.runOnMainSync(() -> activity.startActivity(consent));
        UiObject2 accept = device.wait(Until.findObject(By.res("android", "button1")), 8000);
        if (accept == null) accept = device.findObject(By.text("确定"));
        if (accept == null) accept = device.findObject(By.text("OK"));
        assertNotNull("VPN consent dialog not available", accept);
        accept.click();
        for (int i=0; i<40 && VpnService.prepare(target)!=null; i++) Thread.sleep(100);
        assertNull("VPN authorization was not granted", VpnService.prepare(target));
    }

    private boolean existingVpn() {
        ConnectivityManager manager = target.getSystemService(ConnectivityManager.class);
        for (Network network : manager.getAllNetworks()) {
            NetworkCapabilities capabilities = manager.getNetworkCapabilities(network);
            if (capabilities != null && capabilities.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) return true;
        }
        return false;
    }

    private void awaitConnected() throws Exception {
        for (int i=0;i<300;i++) {
            String value = StillwindVpnService.currentState();
            if (!value.isEmpty() && !value.equals("starting") && !value.equals("failed")) return;
            if (value.equals("failed")) fail("VPN service reported failed");
            Thread.sleep(100);
        }
        fail("VPN core did not become ready");
    }

    private JSONObject controller(String path) throws Exception {
        HttpURLConnection connection = (HttpURLConnection) new URL("http://127.0.0.1:"+controllerPort+path).openConnection();
        connection.setConnectTimeout(3000); connection.setReadTimeout(3000);
        connection.setRequestProperty("Authorization", "Bearer smoke-local-only");
        try (InputStream input = connection.getInputStream()) {
            assertEquals(200, connection.getResponseCode());
            ByteArrayOutputStream body = new ByteArrayOutputStream();
            byte[] buffer = new byte[8192]; int count;
            while((count=input.read(buffer))>=0) { if(body.size()+count>4*1024*1024)throw new IllegalStateException("Controller response exceeded 4 MiB");body.write(buffer,0,count); }
            return new JSONObject(new String(body.toByteArray(), StandardCharsets.UTF_8));
        } finally { connection.disconnect(); }
    }

    @Test public void isolatedGoValidationAndFileContracts() throws Exception {
        File sandbox = new File(target.getFilesDir(), "smoke-cli");
        File report = new File(target.getFilesDir(), "smoke-cli-report.json");
        File executable = new File(target.getApplicationInfo().nativeLibraryDir, "libnsgo.so");
        File log = new File(target.getCacheDir(), "smoke-cli.log");
        ProcessBuilder builder = new ProcessBuilder(executable.getAbsolutePath(), "--validate", "--data-dir", sandbox.getAbsolutePath(), "--validation-output", report.getAbsolutePath());
        builder.environment().put("NSGO_DATA_DIR", target.getFilesDir().getAbsolutePath());
        builder.environment().put("NSGO_CACHE_DIR", target.getCacheDir().getAbsolutePath());
        builder.environment().remove("STILLWIND_VPN_SOCKET");
        builder.redirectErrorStream(true).redirectOutput(log);
        Process process = builder.start();
        if (!process.waitFor(90, TimeUnit.SECONDS)) { process.destroyForcibly(); fail("CLI validation timed out"); }
        assertTrue("CLI report missing; see " + log, report.isFile());
        JSONObject result = new JSONObject(new String(Files.readAllBytes(report.toPath()), StandardCharsets.UTF_8));
        assertTrue("Go validation failed: " + result.getJSONArray("checks"), result.getBoolean("passed"));
        assertEquals(0, process.exitValue());
        Bundle summary = new Bundle(); summary.putString("stillwind.goReport", report.getAbsolutePath()); instrumentation.sendStatus(2, summary);
    }

    @Test public void nativeMenuPluginModuleAndVisibleForm() throws Exception {
        seedProfile("");
        File plugin = new File(data, "plugins/plugin-smoke.js");
        write(new File(data, "plugins/helper.js"), "export const format = text => 'module:' + text;");
        write(plugin, "import {format} from './helper.js'; export const onRun = async () => { const result=await Plugins.ShowNativeUI({title:'Stillwind smoke form',fields:[{key:'answer',title:'Smoke answer',type:'text'}]}); await Plugins.WriteFile('ui-result.txt',format(result.answer)); }; ");
        JSONObject entry = new JSONObject().put("Name", "smoke-module").put("File", plugin.getName()).put("Source", plugin.getAbsolutePath()).put("Disabled", false);
        write(new File(data, "plugins/manifest.json"), new JSONArray().put(entry).toString());
        launch();
        click("复制选中的配置");
        navigate("插件");
        UiObject2 number = find("插件编号"); number.setText("1");
        click("手动触发插件 onRun");
        assertNotNull("Native plugin form not rendered", device.wait(Until.findObject(By.text("Stillwind smoke form")), 10000));
        find("Smoke answer").setText("validated");
        click("确定");
        File marker = new File(data,"ui-result.txt");
        for (int i=0;i<100&&!marker.isFile();i++) Thread.sleep(100);
        assertTrue("Form callback marker missing", marker.isFile());
        assertEquals("module:validated", new String(Files.readAllBytes(marker.toPath()), StandardCharsets.UTF_8));
        JSONObject library = new JSONObject(new String(Files.readAllBytes(new File(data,"profile-library.json").toPath()), StandardCharsets.UTF_8));
        assertTrue("Native profile CRUD did not persist", library.getJSONArray("Profiles").length() >= 2);
    }

    @Test public void vpnAuthorizationStartActivityRestoreRestartAndCleanup() throws Exception {
        Assume.assumeFalse("Existing VPN detected; leave the user's connection unchanged", existingVpn());
        // Only the shell is included. This verifies lifecycle without routing user apps.
        seedProfile("com.android.shell");
        launch(); authorizeVpn();
        target.startForegroundService(new Intent(target,StillwindVpnService.class).setAction(StillwindVpnService.START));
        awaitConnected();
        assertFalse("Controller version missing", controller("/version").getString("version").isEmpty());
        JSONObject before = controller("/connections");
        String testApk = instrumentation.getContext().getApplicationInfo().sourceDir;
        String probe = device.executeShellCommand("CLASSPATH="+shellQuote(testApk)+" app_process /system/bin io.github.ked33.stillwind.StillwindNetworkProbe https://example.com");
        assertTrue("Shell HTTPS probe failed: "+probe, probe.contains("\"passed\":true"));
        JSONObject after = controller("/connections");
        long oldBytes = before.optLong("uploadTotal") + before.optLong("downloadTotal");
        long newBytes = after.optLong("uploadTotal") + after.optLong("downloadTotal");
        assertTrue("HTTPS did not cross the Mihomo TUN", newBytes > oldBytes);
        String firstSession = StillwindVpnService.connection;
        instrumentation.runOnMainSync(() -> activity.finish()); activity = null;
        launch();
        assertEquals("Activity recreation stopped the VPN", firstSession, StillwindVpnService.connection);
        target.stopService(new Intent(target,StillwindVpnService.class));
        for(int i=0;i<100&&!StillwindVpnService.currentState().isEmpty();i++)Thread.sleep(100);
        assertTrue("VPN status remained after stop", StillwindVpnService.currentState().isEmpty());
        target.startForegroundService(new Intent(target,StillwindVpnService.class).setAction(StillwindVpnService.START));
        awaitConnected();
        assertNotEquals("Restart reused stale session", firstSession, StillwindVpnService.connection);
        target.stopService(new Intent(target,StillwindVpnService.class));
        for(int i=0;i<100&&!StillwindVpnService.currentState().isEmpty();i++)Thread.sleep(100);
        assertTrue(StillwindVpnService.currentState().isEmpty());
        assertFalse("VPN transport leaked after stop", existingVpn());
    }

    @Test public void applicationAllowDenyListsPersistAndAffectVpnTraffic() throws Exception {
        Assume.assumeFalse("Existing VPN detected; leave user VPN unchanged",existingVpn());
        seedProfile("");
        String allow=AndroidVpnSettings.save(target,"{\"override\":true,\"mode\":\"allow\",\"packages\":[\"com.android.shell\"],\"dnsHijacking\":true}");
        assertEquals("allow",new JSONObject(allow).getString("mode"));
        assertEquals("com.android.shell",AndroidVpnSettings.load(target).getJSONArray("packages").getString(0));
        JSONArray applications=new JSONArray(AndroidVpnSettings.applications(target));
        boolean shellFound=false;
        for(int i=0;i<applications.length();i++){JSONObject app=applications.getJSONObject(i);assertNotEquals(target.getPackageName(),app.getString("packageName"));if(app.getString("packageName").equals("com.android.shell")){shellFound=true;assertTrue(app.getBoolean("system"));}}
        assertTrue("System shell missing from application picker",shellFound);
        launch();authorizeVpn();
        navigate("Android 应用与 VPN 选项");
        click("读取已安装应用与 VPN 设置");
        find("搜索应用名称或包名").setText("com.android.shell");
        click("显示系统应用");
        assertNotNull("Picker filter did not expose shell",device.wait(Until.findObject(By.textContains("com.android.shell")),5000));
        click("取消当前筛选结果");click("全选当前筛选结果");click("保存应用与 VPN 设置");
        for(int i=0;i<50&&!AndroidVpnSettings.load(target).optString("mode").equals("allow");i++)Thread.sleep(100);
        assertEquals("allow",AndroidVpnSettings.load(target).getString("mode"));
        target.startForegroundService(new Intent(target,StillwindVpnService.class).setAction(StillwindVpnService.START));awaitConnected();
        long before=controller("/connections").optLong("downloadTotal");
        String testApk=instrumentation.getContext().getApplicationInfo().sourceDir;
        String probe=device.executeShellCommand("CLASSPATH="+shellQuote(testApk)+" app_process /system/bin io.github.ked33.stillwind.StillwindNetworkProbe https://example.com");
        assertTrue("Allowed shell traffic failed",probe.contains("\"passed\":true"));
        assertTrue("Allow-selected policy did not route shell traffic",controller("/connections").optLong("downloadTotal")>before);
        target.stopService(new Intent(target,StillwindVpnService.class));
        for(int i=0;i<100&&!StillwindVpnService.currentState().isEmpty();i++)Thread.sleep(100);
        AndroidVpnSettings.save(target,"{\"override\":true,\"mode\":\"deny\",\"packages\":[\"com.android.shell\"],\"dnsHijacking\":true}");
        // Inspect the actual Builder without establishing a deny-mode tunnel that
        // would route other applications. Allow-mode traffic was tested above.
        class TestVpnService extends VpnService { TestVpnService(Context context){attachBaseContext(context);} }
        VpnService service=new TestVpnService(target);
        VpnService.Builder builder=service.new Builder();
        AndroidVpnSettings.packages(target,builder,1,new java.util.ArrayList<>());
        java.lang.reflect.Field configuration=builder.getClass().getDeclaredField("mConfig");configuration.setAccessible(true);
        Object config=configuration.get(builder);java.lang.reflect.Field denied=config.getClass().getField("disallowedApplications");
        Object excluded=denied.get(config);
        assertTrue("Builder did not retain deny-selected list",excluded instanceof java.util.List && ((java.util.List<?>)excluded).contains("com.android.shell") && ((java.util.List<?>)excluded).contains(target.getPackageName()));
        assertEquals("deny",AndroidVpnSettings.load(target).getString("mode"));
        String persisted=new String(Files.readAllBytes(new File(data,"android-vpn-settings.json").toPath()),StandardCharsets.UTF_8);
        assertEquals("deny",new JSONObject(persisted).getString("mode"));
        Bundle policyReport=new Bundle();policyReport.putString("stillwind.denySelected","Builder contract only; no whole-device deny tunnel");instrumentation.sendStatus(2,policyReport);
        try{AndroidVpnSettings.save(target,"{\"override\":true,\"mode\":\"allow\",\"packages\":[\""+target.getPackageName()+"\"]}");fail("Allowed Stillwind itself");}catch(IllegalArgumentException expected){}
    }

    private static String shellQuote(String value) { return "'" + value.replace("'", "'\\''") + "'"; }
}
