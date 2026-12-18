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

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        view = new NsgoView(this);
        view.setStorageDirectory(getFilesDir());
        view.handle("stillwind.vpn.prepare", (data, reply) -> prepareVpn(reply));
        setContentView(view);
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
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
        if (vpnAuthorization != null) {
            vpnAuthorization.reject("Android activity 已关闭");
            vpnAuthorization = null;
        }
        view.stop();
        super.onDestroy();
    }
}
