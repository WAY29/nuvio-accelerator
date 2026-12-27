// Opt-in libmpv implementation for Nuvio's NUVIO_LIBMPV_PATH (Windows x64).
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <winhttp.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <wchar.h>

#define EXPORT __declspec(dllexport)
typedef void *Handle;

// The main player and the inline trailer renderer use different libmpv APIs.
#define FORWARDED(X) \
    X(int, mpv_initialize, (Handle h), (h)) \
    X(int, mpv_set_option_string, (Handle h, const char *n, const char *v), (h,n,v)) \
    X(int, mpv_set_property, (Handle h, const char *n, int f, void *v), (h,n,f,v)) \
    X(int, mpv_set_property_string, (Handle h, const char *n, const char *v), (h,n,v)) \
    X(int, mpv_get_property, (Handle h, const char *n, int f, void *v), (h,n,f,v)) \
    X(char *, mpv_get_property_string, (Handle h, const char *n), (h,n)) \
    X(int, mpv_request_log_messages, (Handle h, const char *level), (h,level)) \
    X(const char *, mpv_error_string, (int e), (e)) \
    X(void *, mpv_wait_event, (Handle h, double timeout), (h,timeout)) \
    X(void, mpv_wakeup, (Handle h), (h)) \
    X(void, mpv_free, (void *ptr), (ptr)) \
    X(int, mpv_render_context_create, (void **out, Handle h, void *params), (out,h,params)) \
    X(uint64_t, mpv_render_context_update, (void *ctx), (ctx)) \
    X(int, mpv_render_context_render, (void *ctx, void *params), (ctx,params)) \
    X(void, mpv_render_context_free, (void *ctx), (ctx))

#define ALL(X) \
    FORWARDED(X) \
    X(Handle, mpv_create, (void), ()) \
    X(int, mpv_set_option, (Handle h, const char *n, int f, void *v), (h,n,f,v)) \
    X(int, mpv_command, (Handle h, const char **args), (h,args)) \
    X(void, mpv_terminate_destroy, (Handle h), (h))

#define DECLARE(ret, name, params, args) static ret (*real_##name) params;
ALL(DECLARE)
static INIT_ONCE once = INIT_ONCE_STATIC_INIT;
static int (*load_config)(Handle, const char *);
static char config_path[32768 * 3];
extern IMAGE_DOS_HEADER __ImageBase;

static BOOL CALLBACK load_mpv(PINIT_ONCE init, void *arg, void **ctx) {
    (void)init; (void)arg; (void)ctx;
    // Nuvio extracts both files to the same versioned folder before calling us.
    HMODULE bridge = GetModuleHandleW(L"player_bridge.dll");
    WCHAR path[32768];
    if (!bridge) return FALSE;
    DWORD len = GetModuleFileNameW(bridge, path, ARRAYSIZE(path));
    if (!len || len >= ARRAYSIZE(path)) return FALSE;
    WCHAR *slash = wcsrchr(path, L'\\');
    if (!slash) return FALSE;
    wcscpy(slash + 1, L"libmpv-2.dll"); // shorter than player_bridge.dll
    HMODULE mpv = LoadLibraryExW(path, NULL, LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32);
    if (!mpv) return FALSE;
#define RESOLVE(ret, name, params, args) \
    real_##name = (ret (*) params)(void *)GetProcAddress(mpv, #name); \
    if (!real_##name) { FreeLibrary(mpv); return FALSE; }
    ALL(RESOLVE)
    load_config = (void *)GetProcAddress(mpv, "mpv_load_config_file");
    len = GetModuleFileNameW((HMODULE)&__ImageBase, path, ARRAYSIZE(path));
    if (len && len < ARRAYSIZE(path) && (slash = wcsrchr(path, L'\\')) &&
        (size_t)(slash - path) + 1 + ARRAYSIZE(L"mpv.conf") <= ARRAYSIZE(path)) {
        wcscpy(slash + 1, L"mpv.conf");
        WideCharToMultiByte(CP_UTF8, 0, path, -1, config_path, sizeof(config_path), NULL, NULL);
    }
    return TRUE;
}

EXPORT Handle mpv_create(void) {
    if (!InitOnceExecuteOnce(&once, load_mpv, NULL, NULL)) return NULL;
    return real_mpv_create();
}

#define FORWARD(ret, name, params, args) EXPORT ret name params { return real_##name args; }
FORWARDED(FORWARD)

// The main bridge sets wid after its cache defaults and before mpv_initialize.
// The trailer renderer doesn't set wid. Pre-init property reads aren't supported.
EXPORT int mpv_set_option(Handle h, const char *name, int format, void *value) {
    int rc = real_mpv_set_option(h, name, format, value);
    if (rc >= 0 && !strcmp(name, "wid") && format == 4 && value && *(int64_t *)value > 0 &&
        load_config && config_path[0]) {
        int status = load_config(h, config_path);
        if (status < 0) fprintf(stderr, "Nuvio Accelerator: mpv.conf: %s\n", real_mpv_error_string(status));
    }
    return rc;
}

// Send the signed URL in the request body, not in the local URL or process arguments.
// Only an opaque ID from the local launcher can replace a loadfile argument.
static int register_url(Handle h, const char *url, char local[96]) {
    WCHAR endpoint[64], route[96], *separator;
    DWORD n = GetEnvironmentVariableW(L"NUVIO_ACCELERATOR", endpoint, ARRAYSIZE(endpoint));
    if (!n || n >= ARRAYSIZE(endpoint)) return 0;
    unsigned long port = wcstoul(endpoint, &separator, 10);
    if (!port || port > 65535 || *separator != L'/' || wcslen(separator + 1) != 32) return 0;
    swprintf(route, ARRAYSIZE(route), L"%ls/%p", separator, h);
    size_t size = url ? strlen(url) : 0;
    if (size > 65536) return 0;

    int ok = 0;
    HINTERNET session = WinHttpOpen(L"NuvioAccelerator", WINHTTP_ACCESS_TYPE_NO_PROXY, NULL, NULL, 0);
    HINTERNET conn = NULL, req = NULL;
    if (!session) return 0;
    WinHttpSetTimeouts(session, 500, 500, 500, 1000);
    conn = WinHttpConnect(session, L"127.0.0.1", (INTERNET_PORT)port, 0);
    if (!conn) goto done;
    req = WinHttpOpenRequest(conn, url ? L"POST" : L"DELETE", route, NULL, NULL, NULL, 0);
    if (!req) goto done;
    if (url) {
        // Read the effective settings, including mpv.conf units and profiles.
        char *cache = real_mpv_get_property_string(h, "options/cache");
        int disabled = cache && !strcmp(cache, "no");
        if (cache) real_mpv_free(cache);
        int64_t limit = 0;
        if (disabled || real_mpv_get_property(h, "options/demuxer-max-bytes", 4, &limit) >= 0) {
            WCHAR header[80];
            swprintf(header, ARRAYSIZE(header), L"X-Mpv-Cache-Bytes: %lld", (long long)limit);
            WinHttpAddRequestHeaders(req, header, (DWORD)-1, WINHTTP_ADDREQ_FLAG_ADD);
        }
    }
    DWORD disabled = WINHTTP_DISABLE_REDIRECTS | WINHTTP_DISABLE_COOKIES;
    if (!WinHttpSetOption(req, WINHTTP_OPTION_DISABLE_FEATURE, &disabled, sizeof(disabled)) ||
        !WinHttpSendRequest(req, NULL, 0, (void *)url, (DWORD)size, (DWORD)size, 0) ||
        !WinHttpReceiveResponse(req, NULL) || !url) goto done;
    DWORD status = 0, bytes = sizeof(status);
    if (!WinHttpQueryHeaders(req, WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
                             NULL, &status, &bytes, NULL) || status != 200) goto done;
    char token[33] = {0};
    for (DWORD pos = 0; pos < 32; pos += bytes) {
        if (!WinHttpReadData(req, token + pos, 32 - pos, &bytes) || !bytes) goto done;
    }
    if (strspn(token, "0123456789abcdef") != 32) goto done;
    snprintf(local, 96, "http://127.0.0.1:%lu/play/%s", port, token);
    ok = 1;
done:
    if (req) WinHttpCloseHandle(req);
    if (conn) WinHttpCloseHandle(conn);
    WinHttpCloseHandle(session);
    return ok;
}

static int main_player(Handle h) {
    int64_t wid = -1;
    // Only the main bridge embeds mpv in an HWND. Trailers use libmpv's render API.
    return real_mpv_get_property(h, "options/wid", 4 /* MPV_FORMAT_INT64 */, &wid) >= 0 && wid > 0;
}

EXPORT int mpv_command(Handle h, const char **args) {
    if (!args || !args[0] || strcmp(args[0], "loadfile") || !args[1] ||
        (_strnicmp(args[1], "https://", 8) && _strnicmp(args[1], "http://", 7)) || !main_player(h)) {
        return real_mpv_command(h, args);
    }
    // Preserve replace/index/start and any other per-file options verbatim.
    const char *copy[16];
    size_t i = 0;
    for (; args[i]; ++i) {
        if (i >= ARRAYSIZE(copy) - 1) return real_mpv_command(h, args);
        copy[i] = args[i];
    }
    copy[i] = NULL;
    char local[96];
    if (!register_url(h, args[1], local)) return real_mpv_command(h, args);
    copy[1] = local;
    return real_mpv_command(h, copy);
}

EXPORT void mpv_terminate_destroy(Handle h) {
    if (h && main_player(h)) register_url(h, NULL, NULL);
    real_mpv_terminate_destroy(h);
}
