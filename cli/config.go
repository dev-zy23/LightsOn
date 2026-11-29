package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/dev-zy23/LightsOn"
)

func LoadSettings(path string) (Settings, error) {
	data := lightson.SettingsJSON
	var document struct {
		CLI Settings `json:"cli"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return Settings{}, fmt.Errorf("读取内置 CLI 配置：%w", err)
	}
	if path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return Settings{}, err
		}
		if err := json.Unmarshal(data, &document); err != nil {
			return Settings{}, fmt.Errorf("读取 CLI 配置：%w", err)
		}
	}
	s := document.CLI
	if s.EventLimit <= 0 || s.EventByteLimit <= 0 || s.DirtyDirectoryLimit <= 0 || s.ScanBatchDirectories <= 0 ||
		s.TextByteLimit <= 0 || s.TextSnapshotLimit <= 0 || s.TextSnapshotByteLimit < s.TextByteLimit ||
		s.DiffLineLimit <= 0 || s.DiffOutputLineLimit <= 0 || s.DiffMatchWorkLimit <= 0 || s.DiffContextLines < 0 || s.ReadBufferBytes <= 0 || s.ProcessLimit < 0 ||
		s.ChartHistoryLimit < 2 || s.MinimumColumns <= 0 || s.MinimumRows <= 0 || s.SplitMinimumColumns < s.MinimumColumns ||
		s.DiffSplitMinimumColumns <= 0 || s.InlineDiffMaxTokens <= 0 || s.InlineDiffWorkLimit <= 0 ||
		s.VisibilityRuleLimit <= 0 || s.PreferenceByteLimit <= 0 || s.WatchRootLimit <= 0 ||
		s.ScanWorkerLimit <= 0 || s.CommandOutputByteLimit <= 0 || s.CommandInputByteLimit <= 0 ||
		s.TerminalScrollbackLines <= 0 || s.TerminalInputByteLimit <= 0 || s.TerminalInputQueueLimit <= 0 ||
		s.TerminalCellLimit <= 0 || s.TextRetryLimit < 0 ||
		!filepath.IsAbs(s.ControlDirectory) || !filepath.IsAbs(s.ShellPath) || s.DataSubpath == "" {
		return Settings{}, errors.New("CLI 配置的数量、容量或界面尺寸无效")
	}
	for _, value := range []float64{s.EventLatencySeconds, s.ReconcileDelaySeconds, s.SystemIntervalSeconds,
		s.ProcessIntervalSeconds, s.PowerIntervalSeconds, s.CapacityIntervalSeconds, s.RenderIntervalSeconds,
		s.ControlTimeoutSeconds, s.ShellStopTimeoutSeconds, s.TextRetryIntervalSeconds} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || seconds(value) <= 0 {
			return Settings{}, errors.New("CLI 配置的时间间隔无效")
		}
	}
	return s, nil
}

func Version() string {
	var version struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(lightson.CLIVersionJSON, &version) == nil && version.Version != "" {
		return version.Version
	}
	return "development"
}
