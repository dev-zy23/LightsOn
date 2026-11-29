package cli

import (
	"context"
	"time"
)

type Settings struct {
	EventLimit                int      `json:"eventLimit"`
	EventByteLimit            int      `json:"eventByteLimit"`
	DirtyDirectoryLimit       int      `json:"dirtyDirectoryLimit"`
	ScanBatchDirectories      int      `json:"scanBatchDirectories"`
	TextByteLimit             int      `json:"textByteLimit"`
	TextSnapshotLimit         int      `json:"textSnapshotLimit"`
	TextSnapshotByteLimit     int      `json:"textSnapshotByteLimit"`
	DiffLineLimit             int      `json:"diffLineLimit"`
	DiffOutputLineLimit       int      `json:"diffOutputLineLimit"`
	DiffMatchWorkLimit        int      `json:"diffMatchWorkLimit"`
	DiffContextLines          int      `json:"diffContextLines"`
	ReadBufferBytes           int      `json:"readBufferBytes"`
	EventLatencySeconds       float64  `json:"eventLatencySeconds"`
	ReconcileDelaySeconds     float64  `json:"reconcileDelaySeconds"`
	SystemIntervalSeconds     float64  `json:"systemIntervalSeconds"`
	ProcessIntervalSeconds    float64  `json:"processIntervalSeconds"`
	PowerIntervalSeconds      float64  `json:"powerIntervalSeconds"`
	CapacityIntervalSeconds   float64  `json:"capacityIntervalSeconds"`
	ProcessLimit              int      `json:"processLimit"`
	ChartHistoryLimit         int      `json:"chartHistoryLimit"`
	RenderIntervalSeconds     float64  `json:"renderIntervalSeconds"`
	SplitMinimumColumns       int      `json:"splitMinimumColumns"`
	DiffSplitMinimumColumns   int      `json:"diffSplitMinimumColumns"`
	InlineDiffMaxTokens       int      `json:"inlineDiffMaxTokens"`
	InlineDiffWorkLimit       int      `json:"inlineDiffWorkLimit"`
	VisibilityRuleLimit       int      `json:"visibilityRuleLimit"`
	PreferenceByteLimit       int      `json:"preferenceByteLimit"`
	WatchRootLimit            int      `json:"watchRootLimit"`
	ScanWorkerLimit           int      `json:"scanWorkerLimit"`
	CommandOutputByteLimit    int      `json:"commandOutputByteLimit"`
	CommandInputByteLimit     int      `json:"commandInputByteLimit"`
	ControlDirectory          string   `json:"controlDirectory"`
	ControlTimeoutSeconds     float64  `json:"controlTimeoutSeconds"`
	ShellPath                 string   `json:"shellPath"`
	ShellStopTimeoutSeconds   float64  `json:"shellStopTimeoutSeconds"`
	TerminalScrollbackLines   int      `json:"terminalScrollbackLines"`
	TerminalInputByteLimit    int      `json:"terminalInputByteLimit"`
	TerminalInputQueueLimit   int      `json:"terminalInputQueueLimit"`
	TerminalCellLimit         int      `json:"terminalCellLimit"`
	TextRetryLimit            int      `json:"textRetryLimit"`
	TextRetryIntervalSeconds  float64  `json:"textRetryIntervalSeconds"`
	MinimumColumns            int      `json:"minimumColumns"`
	MinimumRows               int      `json:"minimumRows"`
	DataSubpath               string   `json:"dataSubpath"`
	TextExtensions            []string `json:"textExtensions"`
	TextNames                 []string `json:"textNames"`
	TraversalExcludedPaths    []string `json:"traversalExcludedPaths"`
	FullDiskAccessSettingsURL string   `json:"fullDiskAccessSettingsURL"`
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

type FileRecord struct {
	Path          string  `json:"path"`
	IsDirectory   bool    `json:"isDirectory"`
	IsSymlink     bool    `json:"isSymlink"`
	Device        uint64  `json:"device"`
	Inode         uint64  `json:"inode"`
	Bytes         int64   `json:"bytes"`
	ModifiedNS    int64   `json:"modifiedNanoseconds"`
	ChangedNS     int64   `json:"changedNanoseconds"`
	Text          *string `json:"text,omitempty"`
	TextNote      string  `json:"textNote,omitempty"`
	TextPending   bool    `json:"textPending,omitempty"`
	TextRetryable bool    `json:"textRetryable,omitempty"`
}

func (f FileRecord) MetadataEqual(other FileRecord) bool {
	return f.Path == other.Path && f.IsDirectory == other.IsDirectory && f.IsSymlink == other.IsSymlink &&
		f.Device == other.Device && f.Inode == other.Inode && f.Bytes == other.Bytes &&
		f.ModifiedNS == other.ModifiedNS && f.ChangedNS == other.ChangedNS
}

type ChangeKind string

const (
	Added    ChangeKind = "added"
	Modified ChangeKind = "modified"
	Deleted  ChangeKind = "deleted"
)

func (k ChangeKind) Symbol() string {
	switch k {
	case Added:
		return "+"
	case Deleted:
		return "-"
	default:
		return "~"
	}
}
func (k ChangeKind) Title() string {
	switch k {
	case Added:
		return "新增"
	case Deleted:
		return "删除"
	default:
		return "修改"
	}
}

type ChangeEvent struct {
	ID         int64       `json:"id"`
	ObservedAt time.Time   `json:"observedAt"`
	Kind       ChangeKind  `json:"kind"`
	Path       string      `json:"path"`
	Before     *FileRecord `json:"before,omitempty"`
	After      *FileRecord `json:"after,omitempty"`
	Note       string      `json:"note,omitempty"`
}

func (e ChangeEvent) Delta() int64 {
	var old, current int64
	if e.Before != nil {
		old = e.Before.Bytes
	}
	if e.After != nil {
		current = e.After.Bytes
	}
	return current - old
}
func (e ChangeEvent) IsDirectory() bool {
	if e.After != nil {
		return e.After.IsDirectory
	}
	return e.Before != nil && e.Before.IsDirectory
}

type WatchStatus struct {
	Phase              string `json:"phase"`
	EntryCount         int64  `json:"entryCount"`
	PendingDirectories int64  `json:"pendingDirectories"`
	IssueCount         int64  `json:"issueCount"`
	LastIssue          string `json:"lastIssue,omitempty"`
	BaselineReady      bool   `json:"baselineReady"`
}
type WatchUpdate struct {
	Events       []ChangeEvent `json:"events,omitempty"`
	Status       WatchStatus   `json:"status"`
	Roots        []string      `json:"roots,omitempty"`
	RootsChanged bool          `json:"rootsChanged,omitempty"`
	Notice       string        `json:"notice,omitempty"`
}

type ProcessMetric struct {
	PID         int32    `json:"pid"`
	Name        string   `json:"name"`
	CPUPercent  *float64 `json:"cpuPercent"`
	MemoryBytes uint64   `json:"memoryBytes"`
}
type MetricsSnapshot struct {
	Timestamp               time.Time       `json:"timestamp"`
	CPUPercent              *float64        `json:"cpuPercent"`
	GPUPercent              *float64        `json:"gpuPercent"`
	MemoryUsedBytes         *uint64         `json:"memoryUsedBytes"`
	MemoryTotalBytes        *uint64         `json:"memoryTotalBytes"`
	CompressedBytes         *uint64         `json:"compressedBytes"`
	SwapBytes               *uint64         `json:"swapBytes"`
	Pressure                string          `json:"pressure"`
	DiskReadBytesPerSecond  *float64        `json:"diskReadBytesPerSecond"`
	DiskWriteBytesPerSecond *float64        `json:"diskWriteBytesPerSecond"`
	ReceiveBytesPerSecond   *float64        `json:"receiveBytesPerSecond"`
	SendBytesPerSecond      *float64        `json:"sendBytesPerSecond"`
	DiskUsedBytes           *uint64         `json:"diskUsedBytes"`
	DiskTotalBytes          *uint64         `json:"diskTotalBytes"`
	BatteryPercent          *float64        `json:"batteryPercent"`
	Charging                *bool           `json:"charging"`
	CPUTemperature          *float64        `json:"cpuTemperature"`
	GPUTemperature          *float64        `json:"gpuTemperature"`
	BatteryTemperature      *float64        `json:"batteryTemperature"`
	ThermalState            string          `json:"thermalState,omitempty"`
	UptimeSeconds           float64         `json:"uptimeSeconds"`
	Processes               []ProcessMetric `json:"processes,omitempty"`
	CPUHistory              []float64       `json:"cpuHistory,omitempty"`
	GPUHistory              []float64       `json:"gpuHistory,omitempty"`
	MemoryHistory           []float64       `json:"memoryHistory,omitempty"`
	DiskHistory             []float64       `json:"diskHistory,omitempty"`
	NetworkHistory          []float64       `json:"networkHistory,omitempty"`
	Notes                   []string        `json:"notes,omitempty"`
}

type DiffLine struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}
type PerformanceRequest struct {
	IncludeProcesses bool
	Sort             string
}
type UIOptions struct {
	Roots           []string
	Settings        Settings
	Version         string
	NoColor         bool
	ASCII           bool
	History         []ChangeEvent
	Visibility      *VisibilityStore
	VisibilityError string
	ManageRoots     func(context.Context, string, []string) ([]string, error)
	ControlSocket   string
}
