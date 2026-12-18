package io.github.ked33.stillwind;

import android.app.PendingIntent;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.net.VpnService;
import android.os.Build;
import android.service.quicksettings.Tile;
import android.service.quicksettings.TileService;

public final class VpnTile extends TileService {
    static void refresh(Context context) {
        requestListeningState(context, new ComponentName(context, VpnTile.class));
    }

    private boolean running() {
        String state = StillwindVpnService.currentState();
        return !state.isEmpty() && !"failed".equals(state);
    }

    @Override
    public void onStartListening() {
        super.onStartListening();
        Tile tile = getQsTile();
        if (tile == null) return;
        String state = StillwindVpnService.currentState();
        tile.setState(running() ? Tile.STATE_ACTIVE : Tile.STATE_INACTIVE);
        tile.setSubtitle("starting".equals(state) ? "连接中" : "failed".equals(state)
                ? "启动失败" : running() ? "已连接" : "已断开");
        tile.updateTile();
    }

    @Override
    public void onClick() {
        super.onClick();
        if (isLocked()) unlockAndRun(this::toggle);
        else toggle();
    }

    private void toggle() {
        Intent service = new Intent(this, StillwindVpnService.class);
        if (running()) {
            stopService(service);
            return;
        }
        if (VpnService.prepare(this) == null) {
            try {
                startForegroundService(service.setAction(StillwindVpnService.START));
                return;
            } catch (RuntimeException unavailable) {
                // Let the user start from the foreground.
            }
        }
        Intent open = new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        if (Build.VERSION.SDK_INT >= 34) {
            startActivityAndCollapse(PendingIntent.getActivity(this, 0, open, PendingIntent.FLAG_IMMUTABLE));
        } else {
            startActivityAndCollapse(open);
        }
    }
}
