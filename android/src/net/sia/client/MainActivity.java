package net.sia.client;

import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.net.VpnService;
import android.os.Bundle;
import android.provider.Settings;
import android.view.View;
import android.view.Window;
import android.webkit.JavascriptInterface;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.TextView;
import android.widget.Toast;

public final class MainActivity extends Activity {
    private static final int VPN_PERMISSION = 104;
    private static final int INSTALL_PERMISSION = 105;
    private WebView web;
    private boolean vpnPermissionPending;
    private boolean installPermissionPending;

    @Override
    public void onCreate(Bundle saved) {
        super.onCreate(saved);
        if (saved != null) {
            vpnPermissionPending = saved.getBoolean("vpnPermissionPending");
            installPermissionPending = saved.getBoolean("installPermissionPending");
        }
        Window window = getWindow();
        window.setStatusBarColor(Color.rgb(94, 114, 228));
        window.setNavigationBarColor(Color.rgb(94, 114, 228));
        if (android.os.Build.VERSION.SDK_INT >= 35) {
            View decor = window.getDecorView();
            decor.setBackgroundColor(Color.rgb(94, 114, 228));
            decor.setOnApplyWindowInsetsListener((view, insets) -> {
                android.graphics.Insets system = insets.getInsets(android.view.WindowInsets.Type.systemBars());
                view.setPadding(system.left, system.top, system.right, system.bottom);
                return insets;
            });
        }
        TextView loading = new TextView(this);
        loading.setText("正在打开 SIA…");
        loading.setPadding(32, 32, 32, 32);
        setContentView(loading);
        new Thread(() -> {
            try {
                String url = Backend.start(getApplicationContext());
                runOnUiThread(() -> openPanel(url));
            } catch (Exception error) {
                runOnUiThread(() -> loading.setText("无法打开 SIA。请关闭应用后重试。"));
            }
        }, "sia-start").start();
    }

    private void openPanel(String url) {
        if (isFinishing() || isDestroyed()) return;
        web = new WebView(this);
        web.setBackgroundColor(Color.rgb(242, 243, 247));
        web.getSettings().setJavaScriptEnabled(true);
        web.getSettings().setAllowFileAccess(false);
        web.getSettings().setAllowContentAccess(false);
        web.getSettings().setGeolocationEnabled(false);
        web.getSettings().setSupportMultipleWindows(false);
        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                Uri target = request.getUrl();
                return !"http".equals(target.getScheme()) || !"127.0.0.1".equals(target.getHost()) ||
                    target.getPort() != 17680 || !request.isForMainFrame();
            }
        });
        web.addJavascriptInterface(new Panel(), "SIAAndroid");
        setContentView(web);
        web.loadUrl(url);
    }

    private final class Panel {
        @JavascriptInterface public String vpnState() {
            return SiaVpn.status;
        }

        @JavascriptInterface public void startVPN() {
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed() || SiaVpn.active || vpnPermissionPending) return;
                Intent permission = VpnService.prepare(MainActivity.this);
                if (permission == null) openVpn();
                else {
                    vpnPermissionPending = true;
                    startActivityForResult(permission, VPN_PERMISSION);
                }
            });
        }

        @JavascriptInterface public void stopVPN() {
            runOnUiThread(() -> {
                vpnPermissionPending = false;
                stopService(new Intent(MainActivity.this, SiaVpn.class));
            });
        }

        @JavascriptInterface public void installUpdate() {
            runOnUiThread(MainActivity.this::installUpdate);
        }
    }

    private void openVpn() {
        startForegroundService(new Intent(this, SiaVpn.class).setAction(SiaVpn.CONNECT));
    }

    private void installUpdate() {
        if (isFinishing() || isDestroyed() || installPermissionPending) return;
        if (getPackageManager().canRequestPackageInstalls()) {
            AndroidUpdate.install(getApplicationContext());
            return;
        }
        Intent permission = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
            Uri.fromParts("package", getPackageName(), null));
        try {
            startActivityForResult(permission, INSTALL_PERMISSION);
            installPermissionPending = true;
        } catch (android.content.ActivityNotFoundException | SecurityException error) {
            Toast.makeText(this, "请在系统设置中允许 SIA 安装应用", Toast.LENGTH_LONG).show();
        }
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request == VPN_PERMISSION && vpnPermissionPending) {
            vpnPermissionPending = false;
            if (result == RESULT_OK) openVpn();
        } else if (request == INSTALL_PERMISSION && installPermissionPending) {
            installPermissionPending = false;
            if (getPackageManager().canRequestPackageInstalls()) installUpdate();
        }
    }

    @Override
    protected void onSaveInstanceState(Bundle saved) {
        super.onSaveInstanceState(saved);
        saved.putBoolean("vpnPermissionPending", vpnPermissionPending);
        saved.putBoolean("installPermissionPending", installPermissionPending);
    }

    @Override
    protected void onDestroy() {
        if (web != null) {
            web.removeJavascriptInterface("SIAAndroid");
            web.destroy();
        }
        if (isFinishing() && !SiaVpn.active) {
            android.content.Context app = getApplicationContext();
            new Thread(() -> Backend.shutdown(app), "sia-stop").start();
        }
        super.onDestroy();
    }
}
