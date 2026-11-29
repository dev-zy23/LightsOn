# 开灯 CLI · LightsOn CLI

[English](README.md)

监听 Mac 上选定的文件夹，查看文件变化、已保存文本的前后差异，以及系统性能。在原来的终端界面内使用真实 shell，通过 `ls`、`cd` 找到项目，再加入监听。

首次公开版本：**0.1.0**。最低支持 **macOS 15**，可构建 Apple 芯片和 Intel 版本；交叉构建成功不等于完成 Intel 真机验证。当前交互界面和提示主要为中文。

## 功能

- 同时监听多个文件夹及其子文件夹，保存选择，每个监听位置独立建立索引。
- 滚动查看新增、修改、移除；较长路径自动换行。
- 对支持的 UTF-8 文本提供左右或统一对比，只给实际变化的单词和数字标色。
- 查看 CPU、内存、磁盘与网络速率、可用的 GPU 和设备读数，以及可排序的进程列表；无法取得的读数显示 `—`。
- 在界面内通过真实 PTY 运行用户的交互 shell，保留补全、历史、别名、管道和脚本。
- 隐藏不关注的位置而继续后台监听，或使用普通滚动文本、逐行 JSON 输出。

## 构建与启动

需要 Go **1.27.4 或更新版本**，以及 Xcode Command Line Tools 或 Xcode。Go 仅用于构建，运行编译后的程序无需安装 Go。

```sh
git clone https://github.com/dev-zy23/LightsOn.git
cd LightsOn
./scripts/build-cli.sh
export PATH="$PWD/bin:$PATH"
lightson
```

这条 `export` 让当前终端会话及内嵌 shell 能找到本次构建的 `lightson`。开灯自身不修改 PATH 或 shell 启动配置。

启动后直接进入界面。第一次使用按 **`r`** 添加文件夹，或按 **`:`** 打开内嵌终端；以后启动会恢复保存的监听范围。

构建同时包含 Apple 芯片和 Intel 的通用程序：

```sh
./scripts/build-cli.sh --universal
```

输出为 `bin/lightson`。构建脚本使用本地临时签名，该签名不等于 Developer ID 签名或苹果公证。

## 查找并监听文件夹

按 `:` 后，使用你原来的 shell：

```sh
pwd
ls -la
cd "$HOME/Documents"
lightson add . "$HOME/Downloads"
lightson roots
lightson remove "$HOME/Downloads"
```

`cd` 只改变 shell 所在位置；`lightson add` 才把一个或多个文件夹加入当前开灯实例。`lightson remove` 停止监听，不删除文件或历史记录。普通文件夹也可以监听，不要求是 Git 仓库。

鼠标点击「返回开灯」只收起终端，shell 和工作位置仍保留；再按 `:` 恢复同一个会话。输入 `exit` 或使用 shell 的 EOF 键（通常是 Ctrl+D）才结束会话。打开或收起终端期间，后台监听继续运行。

终端获得键盘焦点时，Esc、Tab、方向键、`q`、Ctrl+C 都传给 shell，不触发开灯主界面的快捷键。粘贴中的 CR、LF、CRLF 统一为一个 LF 换行；普通 Ctrl+J 按键保持原义。主屏历史可用鼠标滚轮或 Shift+PgUp/PgDn 查看，全屏程序会收到自己的翻页键。当前没有转发应用鼠标协议，也不支持全部高级终端协议。

shell 通过 `LIGHTSON_CONTROL_SOCKET` 识别当前实例，目录命令通过仅当前用户可连接的本机 Unix socket 通信，不开放网络端口。使用目录命令前需要先运行开灯；`--data-dir` 可以指定其他实例的数据位置。

## 主界面按键

| 按键 | 功能 |
|---|---|
| `1` / `2` / `3`、Tab | 文件变化／内容对比／性能监控 |
| 方向键 | 选择记录、滚动内容 |
| PgUp / PgDn | 按屏幕行翻阅变化列表 |
| Enter | 打开选中文件的对比 |
| `d` | 左右／统一对比 |
| `r` | 管理监听文件夹 |
| `:` | 打开或恢复内嵌 shell |
| `h` / `H` / `v` | 隐藏位置／管理隐藏规则／显示隐藏记录 |
| `p` | 停留当前阅读位置，后台继续监听 |
| End | 跟随最新变化 |
| `s` / `?` | 状态详情／按键帮助 |
| `c` / `m` / `n` / `i` | 按 CPU／内存／名称／PID 排序进程 |
| `q` / Ctrl+C | 从主界面退出 |

隐藏只是显示筛选，不会让文件在 Finder 中隐藏，也不会停止后台记录。

## 命令行用法

请将示例替换为实际存在的文件夹：

```sh
lightson watch "$HOME/Documents" "$HOME/Downloads"
lightson monitor
lightson watch "$HOME/Documents" --plain
lightson watch "$HOME/Documents" --json --duration 10s
lightson watch "$HOME/Documents" --once
lightson --help
```

`--plain` 输出滚动文本，`--json` 每行输出一个 JSON 对象。`monitor` 只启动性能监控，不恢复文件夹。`--once` 在初次检查和起始性能采样后退出。其他选项包括 `--data-dir`、`--config`、`--interval`、`--process-limit`、`--no-color`、`--ascii`，也支持 `NO_COLOR`。

## 数据保存与资源限制

默认配置位于 [config/settings.json](config/settings.json)。通过 `--config` 提供 JSON 覆盖配置，设置项放在 `cli` 对象内。

本地资料默认位于 `~/Library/Application Support/LightsOn/CLI/`。交互模式中，每个监听根目录使用独立的 SQLite 索引；`Workspace.json` 保存监听范围，`Preferences.json` 保存隐藏规则。内容副本和历史可能含有私人文本，应像被监听文件一样保护。`--data-dir` 可以修改资料位置。开灯会排除自身资料和控制文件，避免记录自己的写入。

| 默认项目 | 上限或间隔 |
|---|---|
| 监听根目录／共享扫描工作位 | 32 个／2 个 |
| 每个根目录保留的事件 | 最多 2000 条，同时不超过 32 MiB |
| 每个根目录保存的文本副本 | 最多 512 份，合计不超过 32 MiB |
| 单份文本／逐行对比输入 | 4 MiB／20000 行 |
| 逐行匹配的估算工作预算／对比输出 | 800 万／1000 个逻辑输出行 |
| 系统／进程／容量采样 | 1 秒／3 秒／5 秒 |
| 温度与电池采样 | 20 秒 |
| 内嵌终端主屏历史／单次输入或粘贴 | 1000 行／64 KiB |

交互历史和内存中的更新缓冲区也有上限。对比和单词匹配预算是估算值，不是耗时或程序总内存保证。超出精确对比预算时，开灯说明原因，不推测变化行或颜色。上游终端模拟器另有最多 10000 行的替代屏幕历史上限，目前不能在开灯中调整。

开灯先启动 FSEvents，再扫描选定范围；支持的位置用 `getattrlistbulk` 批量读取文件信息，否则使用普通读取。SQLite 保存索引和扫描任务。实际变化优先检查，初次扫描也继续推进；符合条件但读取时不稳定的文本，最多自动重试 3 次、每次间隔 1 秒。差异计算在绘制循环之外完成。

## 记录的含义与限制

- **FSEvents 只提供变化线索，不提供文件正文。** 快速保存可能被合并，短暂出现又移除的文件可能没有记录，不能保证每次保存或中间版本都留下。
- **文本对比需要此前保存过内容。** 文件类型、UTF-8 校验、权限和预算都会影响副本保存。启动及普通扫描可以在尝试预算内补存符合规则的当前内容，但不能补回过去未保存的正文。
- **重启后核对的是当前状态。** 本版没有持久保存用于重放的 FSEvents 进度，不能还原开灯关闭期间的每一步操作。
- **大小未变不代表内容相同。** 图片、视频、二进制及不支持的文本只比较文件信息。文件夹自身的元数据大小不会当作全部子文件的容量。
- **移除可能是移出监听范围或移入废纸篓。** 重命名目前按移除和新增表示；不跟随符号链接，其他挂载文件系统需要明确选择。
- **取不到的硬件读数不等于零。** GPU、电池、温度是否可用取决于机型和系统接口。网络速率包含局域网与 VPN 的物理链路流量，不再叠加隧道计数。

访问受保护位置可能需要给启动开灯的终端应用授权。遇到拒绝访问时，检查「系统设置 → 隐私与安全性 → 完全磁盘访问权限」，之后重启相应终端应用。文件自身权限及其他 macOS 限制仍可能生效，开灯不会自行授予权限。

文件监控以读取用户文件为主。你在内嵌 shell 主动执行的命令，保留正常的文件写入和网络访问等作用。

## 开发

在 macOS 本机运行检查：

```sh
go test ./...
go test -race ./...
go vet ./...
```

测试使用临时资料和模拟或隔离终端。修改原生接口时应构建两种架构；具备条件时，另外在 Intel 硬件验证行为。

```text
cmd/lightson/             命令入口与分发
cli/                      监听、SQLite、文本对比、终端界面和性能读数
config/settings.json      CLI 默认配置
config/build.env          最低 macOS 部署版本
scripts/build-cli.sh      本机架构和通用构建
licenses/                 第三方许可声明
```

欢迎提交 Issue 和 Pull Request。报告问题时请附开灯版本、macOS 版本、芯片架构和复现步骤；附加日志或记录库前请移除私人路径及文件内容。

## 许可证

开灯代码采用 **GPL-3.0-only**，见 [LICENSE](LICENSE)。依赖保留各自的许可证，见 [THIRD-PARTY-LICENSES](THIRD-PARTY-LICENSES) 和 [Go 依赖声明](licenses/Go-Dependencies.txt)。
