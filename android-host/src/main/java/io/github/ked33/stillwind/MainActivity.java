package io.github.ked33.stillwind;

import android.app.Activity;
import android.content.Intent;
import android.os.Bundle;
import dev.oneo.nsgo.NsgoView;

public final class MainActivity extends Activity {
    private NsgoView view;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        view = new NsgoView(this);
        view.setStorageDirectory(getFilesDir());
        setContentView(view);
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        view.activityResult(request, result, data);
    }

    @Override
    protected void onDestroy() {
        view.stop();
        super.onDestroy();
    }
}
