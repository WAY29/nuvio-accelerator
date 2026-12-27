# nuvio-accelerator

给 Windows x64 的 Nuvio Desktop 内置播放器增加 HTTP 多连接分块读取。适用于 Stremio Addon 已经配置好 TorBox 并返回视频直链或跳转地址的场景。**不需要把 API Key 交给启动器，也不需要编译或修改 Nuvio。**

## 使用

1. **完全退出 Nuvio**（包括托盘）。把便携 ZIP 解压到自己可写、其他用户不可修改的 Windows 本地目录，不要覆盖 Nuvio 的程序文件。
2. 确保 `nuvio-accelerator.exe`、`nuvio-mpv.dll`、`hydraria.exe`、`mpv.conf` 在同一目录，双击 `nuvio-accelerator.exe`。不要单独运行 Hydraria。覆盖升级前先保留自己修改过的 `mpv.conf`。
3. 保持终端窗口打开，用原来的 Addon 和 Nuvio **内置播放器**选片。出现 `Accelerated playback` 表示已建任务。打开终端打印的 `http://127.0.0.1:端口/` 可看吞吐量。`Direct playback` 表示探测或建任务失败，已将原地址交回播放器。
4. 退出 Nuvio 后启动器会关闭自己启动的 Hydraria。要停用加速，直接从原快捷方式启动 Nuvio；无需卸载。

**控制台会在探测前打印完整的 `Nuvio URL`**。这是 Nuvio 传入的原始地址，可能是 Addon 跳转入口，不一定是最终 CDN 地址。路径和查询参数都可能包含密钥，分享日志或截图前请遮住这行。程序不会主动将日志写入文件。

启动器会从 Windows 注册表查找安装位置。手动指定路径或并发上限（PowerShell）：

```powershell
.\nuvio-accelerator.exe -nuvio 'D:\App\Nuvio\Nuvio.exe' -threads 4
```

`-threads` 默认 4，范围 1–16，指单文件的并发分块数，不是解码线程。TorBox [对单个 CDN 文件允许最多 16 个连接](https://support.torbox.app/en/articles/15030073-why-are-zip-files-slow-downloading-to-my-computer)，其他程序也可能占用连接。多连接不保证提速。

## 播放缓存和故障恢复

直接编辑适配器旁的 UTF-8 `mpv.conf`，重新打开视频生效。主播放器在设置窗口时用 libmpv 原生配置解析器加载它，不读取系统 mpv 配置。移走该文件恢复 Nuvio 原有参数。只使用可信配置，避免覆盖 `wid` 或启用不受信任的脚本。

- **mpv** 负责播放缓冲。默认 `cache=yes`、预读目标 120 秒、前向最多 800 MiB、回看最多 200 MiB。这是按需上限，不承诺高码率片源一定能缓存 120 秒。客户端网络超时 60 秒，重连延迟上限 5 秒，保留 Nuvio 原有的网络错误和 HTTP 状态码重试设置。
- **Hydraria** 只负责按需并发取数据，不做整片预缓存。适配器将 mpv 实际前向上限传给启动器；每个播放请求按前向上限的 1/4、最多 64 MiB 分批读取。比如 800 MiB 对应 64 MiB，128 MiB 对应 32 MiB。播放器不再读时不会继续开新窗口，当前窗口仍可能下载完。这个大小不是磁盘文件大小上限。设 `cache=no` 或前向上限为 0 会直连。
- **上游断流**：4 路共享恢复状态。失败后只允许一路试探，等待时间为 1、2、4、8、16 秒，较长的 `Retry-After` 优先。对经 Addon 跳转的地址会重新解析，限制刷新频率；拒绝大小或可比 ETag 不一致的替换源。恢复后重新开放并发。
- **本机后端中断**：启动器尝试从缺失字节用单连接读完当前窗口，下一窗口再用 Hydraria。启动阶段探测或建任务失败仍回退直连。若同一 CDN 节点持续不可达，重试不能替代线路切换；请在 TorBox 更换 CDN 后重新选片。

## 工作方式与限制

- 启动器只为本次启动的 Nuvio 设置 `NUVIO_LIBMPV_PATH` 和本机通信参数。适配器从已加载的 `player_bridge.dll` 旁边打开 Nuvio 同版本的 `libmpv-2.dll`，不改注册表、系统环境变量或安装目录，不监听键盘。目标接口为 Nuvio Desktop 1.1.44；升级后若不兼容，请用原版快捷方式启动。
- 主播放器的 HTTP(S) `loadfile` 先登记在本机。播放开始时用 `Range: bytes=0-0` 跟随 Addon 跳转。确认是支持分段且大小已知的视频后，为这次播放创建 Hydraria 任务。分块通过本地转发器直接访问解析后的 CDN 地址，不逐块访问 Addon。并发请求使用独立的上游 HTTP/1.1 连接。
- 不限 TorBox 域名。跳过本地文件、回环/私网 IP 直链、明确的 `.m3u8` / `.mpd` 列表、分离音视频 EDL 和内嵌预告片。不改变离线下载或外部播放器。依赖特殊认证或无法续期的一次性链接可能需要重新选片。
- 两个服务均只绑定 `127.0.0.1` 的临时端口。原始链接及支持的请求头只在启动器内存中处理，不写入 Hydraria 任务；跨站跳转不转发 `Authorization` 和 `Cookie`。Hydraria 面板本身没有鉴权，活动任务的本机链接仍可用于读取视频，**不要共享链接或暴露端口**。`persist=false`、`cache=false` 不等同于完全不写盘：Hydraria 仍可能暂存分片，正常退出时清理本次工作目录。

## WSL2 构建

需要 Go 1.26、Make、MinGW-w64 x64 GCC、curl、zip、unzip 和 sha256sum。`make test` 的竞态检测还需本机 C 编译器。

```sh
make test
make package
```

`make build` 只编译启动器和适配器。`make package` 另行下载 [Hydraria v0.2.0 官方 Windows x64 ZIP](https://github.com/qy527145/hydraria/releases/tag/v0.2.0)，校验 Makefile 中固定的 SHA-256，再把原版 EXE 和许可证放入 `dist/nuvio-accelerator-windows-x64.zip`。运行时不下载程序，无需 Rust、JDK 或 Visual Studio。Hydraria 为独立进程，通过 REST API 集成，使用该版本支持的 `volumes` 和 `max_per_volume`。

使用对应平台的 Hydraria v0.2.0 做本地集成测试（只用模拟 Addon 和视频数据）：

```sh
HYDRARIA_BIN=/absolute/path/to/hydraria go test -race -tags=integration -run '^TestHydraria$' -v
```

测试 Windows DLL：在 WSL2 运行 `GOOS=windows GOARCH=amd64 go test -c -tags=integration -o dist/abi-test.exe`，将测试 EXE、`nuvio-mpv.dll`、默认 `mpv.conf` 和 `hydraria.exe` 放在同一 Windows 目录。在 PowerShell 设置 `$env:NUVIO_TEST_BRIDGE` 为已安装版本 `player_bridge.dll` 的绝对路径（通常在 `%LOCALAPPDATA%\Nuvio\Cache\native-player-bridge\windows\<版本目录>`），设置 `$env:HYDRARIA_BIN=(Get-Item .\hydraria.exe).FullName`，再运行 `.\abi-test.exe '-test.v'`。此测试使用真实 libmpv、Hydraria 和模拟视频源，不启动 Nuvio 界面。
