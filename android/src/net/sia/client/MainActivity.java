package net.sia.client;

import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.net.VpnService;
import android.os.Bundle;
import android.view.View;
import android.view.Window;
import android.webkit.JavascriptInterface;
import android.webkit.WebResourceRequest;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.TextView;

public final class MainActivity extends Activity {
    private static final int VPN_PERMISSION = 104;
    private WebView web;

    @Override
    public void onCreate(Bundle saved) {
        super.onCreate(saved);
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
                Intent permission = VpnService.prepare(MainActivity.this);
                if (permission == null) openVpn();
                else startActivityForResult(permission, VPN_PERMISSION);
            });
        }

        @JavascriptInterface public void stopVPN() {
            runOnUiThread(() -> stopService(new Intent(MainActivity.this, SiaVpn.class)));
        }
    }

    private void openVpn() {
        startForegroundService(new Intent(this, SiaVpn.class).setAction(SiaVpn.CONNECT));
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request == VPN_PERMISSION && result == RESULT_OK) openVpn();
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
