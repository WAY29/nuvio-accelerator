package nuvio.accelerator;

import java.io.IOException;
import java.lang.classfile.ClassFile;
import java.lang.classfile.ClassTransform;
import java.lang.classfile.Opcode;
import java.lang.classfile.instruction.FieldInstruction;
import java.lang.constant.ClassDesc;
import java.lang.constant.MethodTypeDesc;
import java.lang.instrument.ClassFileTransformer;
import java.lang.instrument.Instrumentation;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.net.HttpURLConnection;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.security.ProtectionDomain;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;

import static java.lang.constant.ConstantDescs.*;

public final class PlaybackAgent implements ClassFileTransformer {
    private static final String CONTROLLER = "com/nuvio/app/features/player/desktop/NativePlayerController";
    private static final String CREATE = "kotlin.jvm.functions.Function12";
    private static final String DISPOSE = "kotlin.jvm.functions.Function1";
    private static final ConcurrentHashMap<Long, String> sessions = new ConcurrentHashMap<>();
    private static String base;
    private static String endpoint;

    public static void premain(String options, Instrumentation instrumentation) {
        String address = System.getenv("NUVIO_ACCELERATOR");
        if (address == null || !address.matches("[0-9]{1,5}/[0-9a-f]{32}")) return;
        base = "http://127.0.0.1:" + address.substring(0, address.indexOf('/'));
        endpoint = "http://127.0.0.1:" + address + "/";
        instrumentation.addTransformer(new PlaybackAgent());
    }

    // Wrap only the main player's callbacks. Both run off the UI thread. Leave
    // the original class untouched if a Nuvio update changes either signature.
    @Override public byte[] transform(ClassLoader loader, String name, Class<?> prior,
                                      ProtectionDomain domain, byte[] bytes) {
        if (!CONTROLLER.equals(name)) return null;
        var cf = ClassFile.of();
        var found = new java.util.HashSet<String>();
        byte[] result = cf.transformClass(cf.parse(bytes), ClassTransform.transformingMethodBodies(
            m -> m.methodName().equalsString("<init>"), (code, element) -> {
                if (element instanceof FieldInstruction field && field.opcode() == Opcode.PUTFIELD
                        && field.owner().asInternalName().equals(CONTROLLER)) {
                    String key = field.name().stringValue();
                    ClassDesc type = field.typeSymbol();
                    if ((key.equals("nativeCreate") && type.equals(ClassDesc.of(CREATE))) ||
                        (key.equals("nativeDispose") && type.equals(ClassDesc.of(DISPOSE)))) {
                        found.add(key);
                        code.ldc(type).invokestatic(ClassDesc.of(PlaybackAgent.class.getName()), "wrap",
                            MethodTypeDesc.of(CD_Object, CD_Object, CD_Class)).checkcast(type);
                    }
                }
                code.with(element);
            }));
        return found.size() == 2 ? result : null;
    }

    // Use Nuvio's own Kotlin interfaces without shipping another Kotlin runtime.
    public static Object wrap(Object callback, Class<?> type) {
        boolean create = type.getName().equals(CREATE);
        return Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type}, (proxy, method, args) -> {
            if (!method.getName().equals("invoke")) return call(callback, method, args);
            if (!create) {
                String id = sessions.remove(args[0]);
                try { return call(callback, method, args); }
                finally { if (id != null) request(id, null); }
            }
            if (!(args[1] instanceof String url) || !(url.startsWith("https://") || url.startsWith("http://"))) {
                return call(callback, method, args);
            }
            String id = UUID.randomUUID().toString();
            String token = request(id, url);
            if (token == null) return call(callback, method, args);
            args[1] = base + "/play/" + token;
            boolean registered = false;
            try {
                Object result = call(callback, method, args);
                if (result instanceof Long handle && handle != 0) {
                    sessions.put(handle, id);
                    registered = true;
                }
                return result;
            } finally {
                if (!registered) request(id, null);
            }
        });
    }

    private static Object call(Object target, Method method, Object[] args) throws Throwable {
        try { return method.invoke(target, args); }
        catch (InvocationTargetException e) { throw e.getCause(); }
    }

    private static String request(String id, String url) {
        HttpURLConnection connection = null;
        try {
            connection = (HttpURLConnection) URI.create(endpoint + id).toURL().openConnection(java.net.Proxy.NO_PROXY);
            connection.setInstanceFollowRedirects(false);
            connection.setConnectTimeout(500);
            connection.setReadTimeout(1000);
            connection.setRequestMethod(url == null ? "DELETE" : "POST");
            if (url != null) {
                byte[] data = url.getBytes(StandardCharsets.UTF_8);
                if (data.length > 65536) return null;
                connection.setDoOutput(true);
                connection.setFixedLengthStreamingMode(data.length);
                try (var out = connection.getOutputStream()) { out.write(data); }
            }
            if (connection.getResponseCode() != 200 || url == null) return null;
            try (var in = connection.getInputStream()) {
                String token = new String(in.readNBytes(33), StandardCharsets.US_ASCII);
                return token.matches("[0-9a-f]{32}") ? token : null;
            }
        } catch (IOException e) {
            return null; // The bridge is optional; never block direct playback on it.
        } finally {
            if (connection != null) connection.disconnect();
        }
    }
}
