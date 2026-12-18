package io.github.ked33.stillwind;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.net.VpnService;
import android.os.ParcelFileDescriptor;
import android.os.Process;

import java.io.DataInputStream;
import java.io.FileDescriptor;
import java.io.IOException;
import java.io.File;
import java.nio.file.Files;
import java.util.UUID;
import java.util.concurrent.TimeUnit;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;

public final class StillwindVpnService extends VpnService {
    static final String START = "io.github.ked33.stillwind.vpn.START";
    static final String STOP = "io.github.ked33.stillwind.vpn.STOP";
    static volatile String connection = "";
    private java.lang.Process core;
    private boolean connected;
    private final String session = UUID.randomUUID().toString();

    static String currentState() {
        String snapshot = connection;
        return snapshot.substring(snapshot.indexOf('|') + 1);
    }

    private void publish(String value) {
        connection = value.isEmpty() ? "" : session + "|" + value;
        VpnTile.refresh(this);
    }
    private static final String CHANNEL = "stillwind.vpn";
    private static final int NOTIFICATION_ID = 1;

    private final Object state = new Object();
    private LocalServerSocket server;
    private LocalSocket client;
    private ParcelFileDescriptor tunnel;
    private boolean stopping;
    private Thread worker;

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && STOP.equals(intent.getAction())) {
            closeSession();
            stopSelf(startId);
            return START_NOT_STICKY;
        }
        if (VpnService.prepare(this) != null) {
            publish("failed");
            stopSelf(startId);
            return START_NOT_STICKY;
        }
        startForeground(NOTIFICATION_ID, notification());
        synchronized (state) {
            if (worker == null && !stopping) {
                publish("starting");
                String name = "stillwind-" + UUID.randomUUID().toString().replace("-", "");
                worker = new Thread(() -> serve(name), "Stillwind VPN");
                worker.start();
            }
        }
        return START_STICKY;
    }

    private void supervise(String name, java.lang.Process child) {
        File ready = new File(getCacheDir(), name);
        try {
            for (int attempt = 0; attempt < 300; attempt++) {
                if (child.waitFor(100, TimeUnit.MILLISECONDS)) return;
                synchronized (state) {
                    if (stopping) return;
                    if (ready.isFile()) {
                        String profile = new String(Files.readAllBytes(ready.toPath()), StandardCharsets.UTF_8);
                        if (profile.isEmpty()) return;
                        connected = true;
                        publish(profile);
                        break;
                    }
                }
            }
            if (connected) child.waitFor();
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
        } catch (IOException failure) {
            android.util.Log.w("StillwindVpn", "Cannot read core state");
        } finally {
            finishWorker();
            ready.delete();
        }
    }

    private void serve(String name) {
        try {
            LocalServerSocket listener;
            synchronized (state) {
                if (stopping) return;
                server = listener = new LocalServerSocket(name);
                File exe = new File(getApplicationInfo().nativeLibraryDir, "libnsgo.so");
                ProcessBuilder builder = new ProcessBuilder(exe.getAbsolutePath());
                builder.directory(getFilesDir());
                builder.environment().put("NSGO_DATA_DIR", getFilesDir().getAbsolutePath());
                builder.environment().put("NSGO_CACHE_DIR", getCacheDir().getAbsolutePath());
                builder.environment().put("STILLWIND_VPN_SOCKET", name);
                builder.redirectErrorStream(true);
                builder.redirectOutput(new File("/dev/null"));
                java.lang.Process child = builder.start();
                core = child;
                new Thread(() -> supervise(name, child), "VPN core monitor").start();
            }
            try (LocalSocket socket = listener.accept()) {
                synchronized (state) {
                    if (stopping || socket.getPeerCredentials().getUid() != Process.myUid()) return;
                    client = socket;
                }
                socket.setSoTimeout(5000);
                DataInputStream request = new DataInputStream(socket.getInputStream());
                int family = request.readUnsignedByte();
                int mtu = request.readUnsignedShort();
                if ((family != '4' && family != '6') || mtu < (family == '6' ? 1280 : 576) || mtu > 9000) {
                    return;
                }
                Builder builder = new Builder()
                        .setSession("Stillwind")
                        .setMtu(mtu)
                        .addAddress("172.30.0.1", 30)
                        .addRoute("0.0.0.0", 0)
                        .addDnsServer("1.1.1.1");
                if (family == '6') {
                    builder.addAddress("fdfe:dcba:9876::1", 126)
                            .addRoute("::", 0);
                }
                int packageMode = request.readUnsignedByte();
                int packageCount = request.readUnsignedByte();
                if (packageMode > 1 || packageCount > 128 || (packageMode == 1 && packageCount == 0)) {
                    return;
                }
                if (packageMode == 0) {
                    builder.addDisallowedApplication(getPackageName());
                }
                for (int i = 0; i < packageCount; i++) {
                    byte[] nameBytes = new byte[request.readUnsignedByte()];
                    request.readFully(nameBytes);
                    String packageName = new String(nameBytes, StandardCharsets.UTF_8);
                    if (getPackageName().equals(packageName)) {
                        if (packageMode == 1) return;
                        continue;
                    }
                    if (packageMode == 1) {
                        builder.addAllowedApplication(packageName);
                    } else {
                        try {
                            builder.addDisallowedApplication(packageName);
                        } catch (android.content.pm.PackageManager.NameNotFoundException ignored) {
                            // An absent app cannot contribute traffic to this session.
                        }
                    }
                }
                ParcelFileDescriptor device = builder.establish();
                if (device == null) return;
                synchronized (state) {
                    if (stopping) {
                        device.close();
                        return;
                    }
                    tunnel = device;
                    socket.setFileDescriptorsForSend(new FileDescriptor[]{device.getFileDescriptor()});
                    socket.getOutputStream().write('T');
                    socket.setFileDescriptorsForSend(null);
                }
                socket.setSoTimeout(0);
                protectSockets(socket);
            }
        } catch (Exception failure) {
            android.util.Log.w("StillwindVpn", "VPN session ended", failure);
        } finally {
            finishWorker();
        }
    }

    private void finishWorker() {
        synchronized (state) {
            if (stopping) return;
            closeSession();
            stopSelf();
        }
    }

    private void protectSockets(LocalSocket socket) throws IOException {
        InputStream input = socket.getInputStream();
        OutputStream output = socket.getOutputStream();
        int command;
        while ((command = input.read()) != -1) {
            FileDescriptor[] descriptors = socket.getAncillaryFileDescriptors();
            boolean allowed = false;
            if (descriptors != null) {
                for (FileDescriptor descriptor : descriptors) {
                    try (ParcelFileDescriptor duplicate = ParcelFileDescriptor.dup(descriptor)) {
                        if (command == 'P' && descriptors.length == 1) {
                            allowed = protect(duplicate.getFd());
                        }
                    } finally {
                        try {
                            android.system.Os.close(descriptor);
                        } catch (android.system.ErrnoException ignored) {
                        }
                    }
                }
            }
            output.write(allowed ? 'A' : 'E');
        }
    }

    private Notification notification() {
        NotificationManager manager = getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "Stillwind VPN", NotificationManager.IMPORTANCE_LOW));
        PendingIntent stop = PendingIntent.getService(this, 0,
                new Intent(this, StillwindVpnService.class).setAction(STOP),
                PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT);
        return new Notification.Builder(this, CHANNEL)
                .setSmallIcon(android.R.drawable.ic_lock_lock)
                .setContentTitle("Stillwind")
                .setContentText("VPN 正在运行")
                .setOngoing(true)
                .addAction(new Notification.Action.Builder(null, "断开", stop).build())
                .build();
    }

    private void closeSession() {
        synchronized (state) {
            if (stopping) return;
            stopping = true;
            publish(!connected && worker != null ? "failed" : "");
            if (core != null && core.isAlive()) core.destroyForcibly();
            close(client);
            close(server);
            close(tunnel);
            client = null;
            server = null;
            tunnel = null;
        }
    }

    private static void close(AutoCloseable resource) {
        if (resource == null) return;
        try {
            resource.close();
        } catch (Exception ignored) {
        }
    }

    @Override
    public void onRevoke() {
        closeSession();
        stopSelf();
        super.onRevoke();
    }

    @Override
    public void onDestroy() {
        closeSession();
        super.onDestroy();
    }
}
