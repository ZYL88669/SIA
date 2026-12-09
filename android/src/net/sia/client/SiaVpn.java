package net.sia.client;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.net.VpnService;
import android.os.Handler;
import android.os.Looper;
import android.os.ParcelFileDescriptor;
import hev.htproxy.TProxyService;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

public final class SiaVpn extends VpnService {
    static final String CONNECT = "net.sia.client.CONNECT";
    private static final String DISCONNECT = "net.sia.client.DISCONNECT";
    private static final String CHANNEL = "sia-vpn";
    private static final int NOTIFICATION = 160;
    static volatile boolean active;
    static volatile String status = "未连接";

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final Runnable check = this::checkConnection;
    private ParcelFileDescriptor tun;
    private boolean tunnelStarted;
    private boolean connecting;
    private boolean destroyed;

    private void checkConnection() {
        if (!Backend.alive() || !TProxyService.TProxyIsRunning()) {
            stopSelf();
            return;
        }
        worker.execute(() -> {
            boolean stopped;
            try {
                stopped = !Backend.proxyRunning(this);
            } catch (Exception ignored) {
                // The backend may be busy restarting a core while applying settings.
                scheduleConnectionCheck();
                return;
            }
            if (stopped) handler.post(() -> { if (!destroyed) stopSelf(); });
            else scheduleConnectionCheck();
        });
    }

    private void scheduleConnectionCheck() {
        handler.post(() -> {
            if (!destroyed && tunnelStarted) handler.postDelayed(check, 1500);
        });
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String action = intent == null ? "" : intent.getAction();
        if (DISCONNECT.equals(action)) {
            stopSelf();
            return START_NOT_STICKY;
        }
        if (!CONNECT.equals(action)) {
            stopSelf();
            return START_NOT_STICKY;
        }
        active = true;
        startForeground(NOTIFICATION, notification());
        if (connecting || tun != null) return START_NOT_STICKY;
        connecting = true;
        status = "正在连接 VPN";
        worker.execute(() -> {
            try {
                boolean running = Backend.proxyRunning(this);
                handler.post(() -> {
                    if (destroyed) return;
                    if (running) connect();
                    else stopSelf();
                });
            } catch (Exception error) {
                handler.post(() -> {
                    if (destroyed) return;
                    status = "VPN 连接失败";
                    stopSelf();
                });
            }
        });
        return START_NOT_STICKY;
    }

    private void connect() {
        try {
            String config = "tunnel:\n  mtu: 1500\n  ipv4: 198.18.0.1\n  ipv6: 'fd23:1768::1'\n"
                + "socks5:\n  address: 127.0.0.1\n  port: 17689\n  udp: 'udp'\n"
                + "mapdns:\n  address: 198.18.0.2\n  port: 53\n  network: 198.19.0.0\n  netmask: 255.255.0.0\n  cache-size: 8192\n"
                + "misc:\n  log-level: error\n";
            File conf = new File(getFilesDir(), "vpn.yaml");
            Files.write(conf.toPath(), config.getBytes(StandardCharsets.UTF_8));
            tun = new Builder().setSession("SIA").setMtu(1500)
                .addAddress("198.18.0.1", 30).addRoute("0.0.0.0", 0)
                .addAddress("fd23:1768::1", 64).addRoute("::", 0)
                .addDnsServer("198.18.0.2").addDisallowedApplication(getPackageName())
                .establish();
            if (tun == null || !TProxyService.TProxyStartService(conf.getPath(), tun.getFd()))
                throw new IOException("无法建立连接");
            tunnelStarted = true;
            status = "VPN 已连接";
            handler.postDelayed(check, 750);
        } catch (Exception | LinkageError error) {
            status = "VPN 连接失败";
            stopSelf();
        } finally {
            connecting = false;
        }
    }

    private Notification notification() {
        NotificationManager manager = getSystemService(NotificationManager.class);
        manager.createNotificationChannel(new NotificationChannel(CHANNEL, "SIA VPN", NotificationManager.IMPORTANCE_LOW));
        int flags = PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE;
        PendingIntent launch = PendingIntent.getActivity(this, 1, new Intent(this, MainActivity.class), flags);
        PendingIntent stop = PendingIntent.getService(this, 2, new Intent(this, SiaVpn.class).setAction(DISCONNECT), flags);
        return new Notification.Builder(this, CHANNEL)
            .setSmallIcon(net.sia.client.R.drawable.sia_icon)
            .setContentTitle("SIA VPN").setContentText("按所选规则处理连接")
            .setContentIntent(launch).setOngoing(true)
            .addAction(new Notification.Action.Builder(null, "断开", stop).build())
            .build();
    }

    @Override
    public void onRevoke() {
        stopSelf();
        super.onRevoke();
    }

    @Override
    public void onDestroy() {
        destroyed = true;
        handler.removeCallbacksAndMessages(null);
        worker.shutdownNow();
        try {
            if (tunnelStarted) TProxyService.TProxyStopService();
        } finally {
            tunnelStarted = false;
            if (tun != null) {
                try { tun.close(); } catch (IOException ignored) {}
                tun = null;
            }
            active = false;
            stopForeground(STOP_FOREGROUND_REMOVE);
            if (!status.equals("VPN 连接失败")) status = "未连接";
            super.onDestroy();
        }
    }
}
