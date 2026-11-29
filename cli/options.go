package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Options struct {
	Mode                              string
	Roots                             []string
	ConfigPath                        string
	DataDirectory                     string
	JSON, Plain, NoColor, ASCII, Once bool
	Duration                          time.Duration
	Interval                          time.Duration
	ProcessLimit                      *int
	Help, ShowVersion                 bool
}

func ParseOptions(args []string) (Options, error) {
	o := Options{Mode: "watch", NoColor: os.Getenv("NO_COLOR") != ""}
	modeSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			o.Roots = append(o.Roots, args[i+1:]...)
			break
		}
		if !modeSet && len(o.Roots) == 0 && (arg == "watch" || arg == "monitor" || arg == "add" || arg == "remove" || arg == "roots") {
			o.Mode = arg
			modeSet = true
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		getValue := func() (string, error) {
			if hasValue {
				return value, nil
			}
			i++
			if i >= len(args) {
				return "", fmt.Errorf("%s 缺少参数", name)
			}
			return args[i], nil
		}
		switch name {
		case "-h", "--help", "help":
			o.Help = true
		case "-v", "--version":
			o.ShowVersion = true
		case "--json":
			o.JSON = true
			o.Plain = true
		case "--plain":
			o.Plain = true
		case "--no-color":
			o.NoColor = true
		case "--ascii":
			o.ASCII = true
		case "--once":
			o.Once = true
			o.Plain = true
		case "--config", "--data-dir":
			v, e := getValue()
			if e != nil {
				return o, e
			}
			if name == "--config" {
				o.ConfigPath = expandHome(v)
			} else {
				o.DataDirectory = expandHome(v)
			}
		case "--duration", "--interval":
			v, e := getValue()
			if e != nil {
				return o, e
			}
			d, e := time.ParseDuration(v)
			if e != nil || d <= 0 {
				return o, fmt.Errorf("%s 需要正的时间，例如 5s 或 1m", name)
			}
			if name == "--duration" {
				o.Duration = d
			} else {
				o.Interval = d
			}
		case "--process-limit":
			v, e := getValue()
			if e != nil {
				return o, e
			}
			n, e := strconv.Atoi(v)
			if e != nil || n < 0 {
				return o, fmt.Errorf("--process-limit 需要非负整数")
			}
			o.ProcessLimit = &n
		default:
			if strings.HasPrefix(arg, "-") {
				return o, fmt.Errorf("未知选项：%s", arg)
			}
			o.Roots = append(o.Roots, arg)
		}
	}
	if o.Mode == "monitor" && len(o.Roots) > 0 {
		return o, fmt.Errorf("monitor 不接收目录；监控文件请使用 watch 路径")
	}
	if !o.Help && !o.ShowVersion {
		if (o.Mode == "add" || o.Mode == "remove") && len(o.Roots) == 0 {
			return o, fmt.Errorf("%s 需要至少一个目录路径", o.Mode)
		}
		if o.Mode == "roots" && len(o.Roots) != 0 {
			return o, fmt.Errorf("roots 不接收目录路径")
		}
	}
	return o, nil
}

func NormalizeRoots(paths []string) ([]string, error) {
	result := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, path := range paths {
		absolute, err := filepath.Abs(expandHome(path))
		if err != nil {
			return nil, err
		}
		absolute, err = filepath.EvalSymlinks(absolute)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("不是目录：%s", absolute)
		}
		if !seen[absolute] {
			seen[absolute] = true
			result = append(result, absolute)
		}
	}
	return result, nil
}

func StateDirectory(options Options, settings Settings) (string, error) {
	base := options.DataDirectory
	if base == "" {
		folder, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(folder, settings.DataSubpath)
	}
	if strings.ContainsRune(base, 0) {
		return "", fmt.Errorf("数据目录含无效字符")
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(strings.Join(options.Roots, "\x00")))
	return filepath.Join(base, hex.EncodeToString(key[:])), nil
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(path, "~/"))
		}
	}
	return path
}

const HelpText = `开灯 LightsOn CLI — 文件变更、内容对比、实时性能

用法：
  lightson watch 目录 [其他目录...]   监控所选目录及其子目录
  lightson monitor                  只显示性能监控
  lightson                          直接进入界面，恢复已保存的监听目录
  lightson add 目录 [其他目录...]     向正在运行的开灯添加监听目录
  lightson remove 目录 [其他目录...]  停止监听这些目录，不删除文件
  lightson roots                    列出正在运行的开灯监听目录

界面内：r 管理多个目录；: 进入真实终端 Shell，exit 返回开灯。
Shell 中的 ls、cd、Tab 等保留原有含义；使用 lightson add/remove/roots 设置监听。

选项（可放在目录前或后）：
  --plain                  普通滚动文本，适合保留终端历史
  --json                   每行一个 JSON 对象，适合管道与工具
  --duration 10s           运行指定时间后正常退出
  --once                   建立一次基线并读取性能后退出
  --interval 1s            系统指标采样间隔
  --process-limit 12       进程表最多显示多少项
  --data-dir 路径          索引与有界文本快照的位置
  --config Settings.json   使用自定义配置（cli 字段）
  --no-color / --ascii     关闭颜色／使用 ASCII
  --version / --help       查看版本／帮助

按键：Tab 或 1/2/3 切页；↑↓ 浏览；Enter 内容对比；Esc 返回。
      d 左右／统一对比；h 隐藏文件或文件夹；H 管理隐藏；v 显示隐藏记录。
      p 停留当前记录（后台继续）；End 定位最新；s 状态；? 帮助；q/Ctrl+C 退出。
      性能页 c/m/n/i 按 CPU／内存／名称／PID 排序。

首次读取建立基线，不把已有文件全部报为新增。重启会后台重新核对。
文本对比依赖事先保留的小型 UTF-8 快照；图片、视频仅比较文件信息。
系统事件可能合并，不能保证还原短暂存在的文件及每次中间写入。
文件删除表示离开监控路径，可能是移走或放进废纸篓。
`
