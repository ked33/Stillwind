package io.github.ked33.stillwind;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.net.VpnService;

public final class VpnBootReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        if (!Intent.ACTION_BOOT_COMPLETED.equals(intent.getAction())
                || !context.getSharedPreferences("vpn", Context.MODE_PRIVATE).getBoolean("boot", false)
                || VpnService.prepare(context) != null) return;
        try {
            context.startForegroundService(new Intent(context, StillwindVpnService.class)
                    .setAction(StillwindVpnService.START));
        } catch (RuntimeException failure) {
            android.util.Log.w("StillwindVpn", "Background start unavailable");
        }
    }
}
