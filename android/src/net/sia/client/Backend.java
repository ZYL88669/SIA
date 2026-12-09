package net.sia.client;

import android.content.Context;
import org.json.JSONObject;

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.Proxy;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.StandardCopyOption;
import java.util.concurrent.TimeUnit;

final class Backend {
    static final String ORIGIN = "http://127.0.0.1:17680";
    private static volatile Process process;

    private Backend() {}

    private static File state(Context context) {
        return new File(context.getFilesDir(), "state");
    }

    static synchronized String start(Context context) throws Exception {
        File stateDir = state(context);
        if (!stateDir.isDirectory() && !stateDir.mkdirs()) throw new IOException("无法创建设置目录");
        if (process == null || !process.isAlive()) {
            File geo = new File(context.getFilesDir(), "geo");
            if (!geo.isDirectory() && !geo.mkdirs()) throw new IOException("无法创建规则目录");
            for (String name : new String[]{"cn-domains.mrs", "cn-domains.srs", "cn-ips.mrs", "cn-ips.srs"}) {
                try (InputStream in = context.getAssets().open("geo/" + name)) {
                    Files.copy(in, new File(geo, name).toPath(), StandardCopyOption.REPLACE_EXISTING);
                }
            }
            File engines = new File(context.getApplicationInfo().nativeLibraryDir);
            process = new ProcessBuilder(new File(engines, "libsiad.so").getAbsolutePath(),
                "serve", "-platform", "android", "-state", stateDir.getAbsolutePath(),
                "-assets", engines.getAbsolutePath(), "-geo", geo.getAbsolutePath())
                .directory(stateDir)
                .redirectErrorStream(true)
                .redirectOutput(new File(context.getCacheDir(), "sia-start.log"))
                .start();
        }
        for (int retry = 0; retry < 32; retry++) {
            try {
                if (call(context, "/api/status", null).has("version")) {
                    return ORIGIN + "/?key=" + token(context);
                }
            } catch (Exception ignored) {}
            if (!process.isAlive()) break;
            Thread.sleep(125);
        }
        throw new IOException("无法启动 SIA，请重新打开应用");
    }

    private static String token(Context context) throws IOException {
        byte[] data = Files.readAllBytes(new File(state(context), "session.key").toPath());
        String key = new String(data, StandardCharsets.UTF_8).trim();
        if (!key.matches("[a-f0-9]{64}")) throw new IOException("设置文件无效");
        return key;
    }

    static JSONObject call(Context context, String path, String payload) throws Exception {
        HttpURLConnection conn = (HttpURLConnection) new URL(ORIGIN + path).openConnection(Proxy.NO_PROXY);
        conn.setConnectTimeout(800);
        conn.setReadTimeout(payload == null ? 1800 : 6000);
        conn.setInstanceFollowRedirects(false);
        conn.setRequestProperty("Authorization", "Bearer " + token(context));
        try {
            if (payload != null) {
                conn.setRequestMethod("POST");
                conn.setRequestProperty("X-SIA-Request", "1");
                conn.setRequestProperty("Content-Type", "application/json");
                conn.setDoOutput(true);
                try (java.io.OutputStream out = conn.getOutputStream()) {
                    out.write(payload.getBytes(StandardCharsets.UTF_8));
                }
            }
            try (InputStream in = conn.getInputStream();
                 java.io.ByteArrayOutputStream out = new java.io.ByteArrayOutputStream()) {
                byte[] buffer = new byte[4096];
                int length;
                while ((length = in.read(buffer)) != -1) {
                    if (out.size() + length > 750000) throw new IOException("节点列表过大");
                    out.write(buffer, 0, length);
                }
                return new JSONObject(out.toString(StandardCharsets.UTF_8.name()));
            }
        } finally {
            conn.disconnect();
        }
    }

    static boolean alive() {
        Process current = process;
        return current != null && current.isAlive();
    }

    static boolean proxyRunning(Context context) throws Exception {
        return call(context, "/api/vpn-state", null).getBoolean("running");
    }

    static synchronized void shutdown(Context context) {
        if (!alive()) return;
        try {
            call(context, "/api/shutdown", "{}");
            if (!process.waitFor(3, TimeUnit.SECONDS)) process.destroy();
        } catch (Exception ignored) {
            process.destroy();
        }
        process = null;
    }
}
