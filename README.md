# Nuvio Accelerator

为 Nuvio Desktop 内置播放器并行预读视频，帮助减少观看 4K 等高码率视频时的缓冲和卡顿。

## 安装

安装 [Nuvio Desktop](https://github.com/NuvioMedia/NuvioDesktop/releases/latest)，再从[加速器发布页](https://github.com/WAY29/nuvio-accelerator/releases)下载对应的包。完整解压到单独的文件夹，不要覆盖 Nuvio 的安装目录。

| 系统 | 下载文件 | 启动方式 |
| --- | --- | --- |
| Windows x64 | `nuvio-accelerator-windows-x64.zip` | 双击 `nuvio-accelerator.exe` |
| Linux x64 | `nuvio-accelerator-linux-x64.tar.gz` | 在解压目录运行 `./nuvio-accelerator` |
| macOS Apple 芯片 | `nuvio-accelerator-macos-arm64.tar.gz` | 在解压目录运行 `./nuvio-accelerator` |
| macOS Intel | `nuvio-accelerator-macos-x64.tar.gz` | 在解压目录运行 `./nuvio-accelerator` |

## 使用

1. 完全退出 Nuvio，包括系统托盘里的程序。
2. 按上表启动加速器，Nuvio 会自动打开。找不到 Nuvio 时，可用 `-nuvio "/完整路径/到/Nuvio"` 指定可执行文件。
3. 用 Nuvio 的**内置播放器**观看视频。点击托盘或菜单栏的双箭头图标查看速度和日志。`Accelerated playback` 表示已加速，`Direct playback` 表示直连。

关闭日志窗口不影响播放。完全退出 Nuvio 后，加速器会自动退出。不需要加速时，用原来的 Nuvio 快捷方式启动即可。

右键托盘图标可设置 Nuvio 路径或退出；设置的路径保存在同目录的 `nuvio-path.txt`，重启加速器后生效。
退出加速器时会同时退出由它启动的 Nuvio。

可选：编辑同目录的 `accelerator.conf` 调整并发上限（默认 4）、分块大小（默认 16 MiB）和预取内存，重启后生效。更新时请保留自己的配置文件。

## Linux 和 macOS 限制（实验性）

- 需保留同目录的 `nuvio-agent.jar`，使用 Nuvio 自带的 Java 25，无需另装 Java。Nuvio 更新可能影响兼容性。**仅 Windows 支持自定义 `mpv.conf`**，其他平台沿用 Nuvio 的播放缓存设置。
- Linux 推荐原生 DEB/RPM 安装，需 GTK 3。缺少 AppIndicator 时会直接打开日志窗口。未验证 AppImage，不支持 Flatpak 沙箱。
- macOS 请将 Nuvio 放在「应用程序」中。加速器未做 Apple 签名公证，系统可能阻止启动，尚未在 Mac 上验证播放。

> 「复制诊断日志」会自动移除播放链接。截图前请遮住 `Nuvio URL` 和 `CDN URL`，里面可能包含账号密钥。
