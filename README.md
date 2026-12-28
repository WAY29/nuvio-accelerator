# Nuvio Accelerator

适用于 Windows x64 的 Nuvio Desktop 播放加速器，帮助减少观看 4K 等高码率视频时的缓冲和卡顿。

## 安装

1. 安装 [Nuvio Desktop](https://github.com/NuvioMedia/NuvioDesktop/releases/latest)。
2. 从[最新版本](https://github.com/WAY29/nuvio-accelerator/releases/latest)下载 `nuvio-accelerator-windows-x64.zip`，完整解压到单独的文件夹，不要覆盖 Nuvio 的安装目录。

## 使用

1. 完全退出 Nuvio，包括系统托盘里的程序。
2. 双击 `nuvio-accelerator.exe`，Nuvio 会自动启动，加速器在 Windows 系统托盘运行。
3. 用 Nuvio 的**内置播放器**观看视频。点击托盘里的双箭头图标查看下载速度、连接复用率和日志。`Accelerated playback` 表示已加速，`Direct playback` 表示直连。

关闭日志窗口不影响播放。完全退出 Nuvio 后，加速器会自动退出。不需要加速时，用原来的 Nuvio 快捷方式启动即可。

可选：用记事本修改同目录的 `accelerator.conf`，调整并发上限（默认 4）、分块大小（默认 16 MiB）和预取内存。完全退出 Nuvio 后重新启动加速器生效。更新时请保留自己的 `accelerator.conf` 和 `mpv.conf`。

> 「复制诊断日志」会自动移除播放链接。截图前请遮住 `Nuvio URL` 和 `CDN URL`，里面可能包含账号密钥。
