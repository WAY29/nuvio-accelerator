package com.nuvio.app.features.player.desktop;

import java.net.HttpURLConnection;
import java.net.Proxy;
import java.net.URI;
import java.util.HashMap;
import kotlin.jvm.functions.*;

// Minimal fixture for the two fields instrumented by the production JAR.
public final class NativePlayerController {
    private final HashMap<Long, String> urls = new HashMap<>();
    private final Function12 nativeCreate = (host, source, headers, lavf, play, start, f, c, d, r, h, s) -> {
        if (!start.equals(12345L) || !headers.equals("headers")) throw new AssertionError();
        if (host.equals(0L)) throw new IllegalStateException("creation failed");
        urls.put((Long) host, (String) source);
        return host;
    };
    private final Function1 nativeDispose = handle -> urls.remove((Long) handle);

    String open(long handle, String source) {
        nativeCreate.invoke(handle, source, "headers", "", true, 12345L, 0f, "", 0, false, false, null);
        return urls.get(handle);
    }

    static void check(String url, int expected) throws Exception {
        if (!url.startsWith("http://127.0.0.1:")) throw new AssertionError("not a local URL");
        var c = (HttpURLConnection) URI.create(url).toURL().openConnection(Proxy.NO_PROXY);
        c.setInstanceFollowRedirects(false);
        c.setRequestProperty("Range", "bytes=3-6");
        if (c.getResponseCode() != expected) throw new AssertionError("HTTP " + c.getResponseCode());
        if (expected == 206 && !new String(c.getInputStream().readAllBytes()).equals("3456")) throw new AssertionError();
        c.disconnect();
    }

    public static void main(String[] args) throws Exception {
        if (!Boolean.getBoolean("options.preserved")) throw new AssertionError("lost JVM options");
        var controller = new NativePlayerController();
        String source = "http://video.invalid/test.mkv";
        for (String direct : new String[]{"file:///test.mkv", "edl://test", "https://video.invalid/test.m3u8"}) {
            if (!direct.equals(controller.open(9, direct))) throw new AssertionError("expected direct playback");
            controller.nativeDispose.invoke(9L);
        }
        String first = controller.open(1, source);
        String second = controller.open(2, source);
        check(first, 206);
        controller.nativeDispose.invoke(1L);
        check(first, 404);
        check(second, 206);
        controller.nativeDispose.invoke(2L);
        check(second, 404);
        try {
            controller.open(0, source);
            throw new AssertionError("lost exception");
        } catch (IllegalStateException expected) {
            if (!expected.getMessage().equals("creation failed")) throw expected;
        }
    }
}
