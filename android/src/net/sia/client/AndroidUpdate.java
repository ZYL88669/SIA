package net.sia.client;

import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageInstaller;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.widget.Toast;

import java.io.File;
import java.io.FileInputStream;
import java.io.OutputStream;
import java.security.DigestInputStream;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.concurrent.atomic.AtomicBoolean;

public final class AndroidUpdate extends BroadcastReceiver {
    private static final String STATUS = "net.sia.client.UPDATE_STATUS";
    private static final String PACKAGE_NAME = "SIA-[0-9]{1,6}\\.[0-9]{1,6}\\.[0-9]{1,6}"
        + "-Android-arm64-v8a-[a-f0-9]{64}\\.apk";
    private static final AtomicBoolean installing = new AtomicBoolean();

    private static final class UpdateFailure extends Exception {
        UpdateFailure(String message) { super(message); }
    }

    static void install(Context context) {
        if (!installing.compareAndSet(false, true)) return;
        showMessage(context, "正在准备安装…");
        new Thread(() -> {
            try {
                String name = Backend.call(context, "/api/core-updates", null).optString("android_package");
                if (!name.matches(PACKAGE_NAME)) throw new UpdateFailure("请先下载 Android 更新包");
                File apk = new File(context.getFilesDir(), "state/software-updates/" + name);
                if (!apk.isFile()) throw new UpdateFailure("找不到 Android 更新包，请重新下载");
                verifyPackage(context, apk);
                openInstaller(context, apk);
            } catch (Exception error) {
                installing.set(false);
                showMessage(context, error instanceof UpdateFailure
                    ? error.getMessage() : "无法准备安装，请检查存储空间后重试");
            }
        }, "sia-android-update").start();
    }

    private static void verifyPackage(Context context, File apk) throws Exception {
        boolean modern = Build.VERSION.SDK_INT >= 28;
        int flags = modern ? PackageManager.GET_SIGNING_CERTIFICATES : PackageManager.GET_SIGNATURES;
        PackageManager packages = context.getPackageManager();
        PackageInfo candidate = packages.getPackageArchiveInfo(apk.getPath(), flags);
        PackageInfo installed = packages.getPackageInfo(context.getPackageName(), flags);
        if (candidate == null || !context.getPackageName().equals(candidate.packageName)) {
            throw new UpdateFailure("更新包无效");
        }
        long availableVersion = modern ? candidate.getLongVersionCode() : candidate.versionCode;
        long installedVersion = modern ? installed.getLongVersionCode() : installed.versionCode;
        if (availableVersion <= installedVersion) throw new UpdateFailure("此安装包版本未高于当前版本");
        Signature[] availableSigners = signers(candidate, modern);
        if (availableSigners == null || availableSigners.length == 0 ||
            !Arrays.equals(availableSigners, signers(installed, modern))) {
            throw new UpdateFailure("更新包签名与当前 SIA 不一致");
        }
    }

    private static Signature[] signers(PackageInfo info, boolean modern) {
        if (!modern) return info.signatures;
        return info.signingInfo == null ? null : info.signingInfo.getApkContentsSigners();
    }

    private static void openInstaller(Context context, File apk) throws Exception {
        PackageInstaller installer = context.getPackageManager().getPackageInstaller();
        PackageInstaller.SessionParams params = new PackageInstaller.SessionParams(
            PackageInstaller.SessionParams.MODE_FULL_INSTALL);
        params.setAppPackageName(context.getPackageName());
        params.setSize(apk.length());
        if (Build.VERSION.SDK_INT >= 31) params.setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_REQUIRED);
        int id = installer.createSession(params);
        boolean committed = false;
        try (PackageInstaller.Session session = installer.openSession(id)) {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            try (DigestInputStream in = new DigestInputStream(new FileInputStream(apk), digest);
                 OutputStream out = session.openWrite("base.apk", 0, apk.length())) {
                byte[] buffer = new byte[64 * 1024];
                int count;
                while ((count = in.read(buffer)) != -1) out.write(buffer, 0, count);
                session.fsync(out);
            }
            StringBuilder hash = new StringBuilder(64);
            for (byte value : digest.digest()) {
                hash.append(Character.forDigit((value & 0xff) >>> 4, 16));
                hash.append(Character.forDigit(value & 0x0f, 16));
            }
            if (!apk.getName().endsWith("-" + hash + ".apk")) {
                apk.delete();
                throw new UpdateFailure("更新包校验失败，请重新下载");
            }
            int flags = PendingIntent.FLAG_UPDATE_CURRENT;
            if (Build.VERSION.SDK_INT >= 31) flags |= PendingIntent.FLAG_MUTABLE;
            Intent callback = new Intent(context, AndroidUpdate.class).setAction(STATUS);
            session.commit(PendingIntent.getBroadcast(context, id, callback, flags).getIntentSender());
            committed = true;
        } finally {
            if (!committed) installer.abandonSession(id);
        }
    }

    @Override
    public void onReceive(Context context, Intent intent) {
        if (!STATUS.equals(intent.getAction())) return;
        installing.set(false);
        int status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            Intent confirmation = Build.VERSION.SDK_INT >= 33
                ? intent.getParcelableExtra(Intent.EXTRA_INTENT, Intent.class)
                : intent.getParcelableExtra(Intent.EXTRA_INTENT);
            if (confirmation != null) {
                try {
                    context.startActivity(confirmation.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
                    return;
                } catch (android.content.ActivityNotFoundException | SecurityException ignored) {}
            }
            showMessage(context, "无法打开 Android 安装，请返回 SIA 重试");
        } else if (status != PackageInstaller.STATUS_SUCCESS && status != PackageInstaller.STATUS_FAILURE_ABORTED) {
            showMessage(context, "Android 更新未安装，请检查系统提示后重试");
        }
    }

    private static void showMessage(Context context, String message) {
        new Handler(Looper.getMainLooper()).post(() -> Toast.makeText(context, message, Toast.LENGTH_LONG).show());
    }
}
