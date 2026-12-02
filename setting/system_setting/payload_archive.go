package system_setting

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
)

const PayloadArchivePolicyOption = "PayloadArchivePolicy"

const (
	PayloadArchiveGzipMemory    = 1 << 20
	PayloadArchiveScratchMemory = 72 << 10
)

type PayloadArchiveScope struct {
	Groups        []string `json:"groups,omitempty"`
	UserIDs       []int    `json:"user_ids,omitempty"`
	ChannelIDs    []int    `json:"channel_ids,omitempty"`
	Models        []string `json:"models,omitempty"`
	ExcludeModels []string `json:"exclude_models,omitempty"`
}

func (s PayloadArchiveScope) MatchesModel(model string) bool {
	return (len(s.Models) == 0 || slices.Contains(s.Models, model)) && !slices.Contains(s.ExcludeModels, model)
}

type PayloadArchivePolicy struct {
	Enabled          bool                `json:"enabled"`
	IncludeError     bool                `json:"include_error"`
	SkipBinary       bool                `json:"skip_binary"`
	MultipartSummary bool                `json:"multipart_summary"`
	StripBase64Media bool                `json:"strip_base64_media"`
	SamplePercent    int                 `json:"sample_percent"`
	Scope            PayloadArchiveScope `json:"scope"`
}

var defaultPayloadArchivePolicy = sync.OnceValue(loadDefaultPayloadArchivePolicy)

func loadDefaultPayloadArchivePolicy() PayloadArchivePolicy {
	policy := PayloadArchivePolicy{
		Enabled:          common.GetEnvOrDefaultBool("PAYLOAD_ARCHIVE_ENABLED", false),
		IncludeError:     common.GetEnvOrDefaultBool("PAYLOAD_ARCHIVE_INCLUDE_ERROR", true),
		SkipBinary:       common.GetEnvOrDefaultBool("PAYLOAD_ARCHIVE_SKIP_BINARY", true),
		MultipartSummary: common.GetEnvOrDefaultBool("PAYLOAD_ARCHIVE_MULTIPART_SUMMARY", true),
		StripBase64Media: common.GetEnvOrDefaultBool("PAYLOAD_STRIP_BASE64_MEDIA", false),
		SamplePercent:    100,
	}
	if value := os.Getenv("PAYLOAD_ARCHIVE_SCOPE"); value != "" {
		scope, err := parsePayloadArchiveScope([]byte(value))
		if err != nil {
			policy.Enabled = false
			common.SysError(common.LogText("Invalid PAYLOAD_ARCHIVE_SCOPE. Payload archiving is disabled."))
		} else {
			policy.Scope = scope
		}
	}
	if value := os.Getenv("PAYLOAD_ARCHIVE_SAMPLE_PERCENT"); value != "" {
		sample, err := strconv.Atoi(value)
		if err != nil || sample < 0 || sample > 100 {
			policy.Enabled = false
			common.SysError(common.LogText("Invalid PAYLOAD_ARCHIVE_SAMPLE_PERCENT. Payload archiving is disabled."))
		} else {
			policy.SamplePercent = sample
		}
	}
	return policy
}

var payloadArchivePolicy atomic.Pointer[PayloadArchivePolicy]

func GetPayloadArchivePolicy() PayloadArchivePolicy {
	if policy := payloadArchivePolicy.Load(); policy != nil {
		return *policy
	}
	return defaultPayloadArchivePolicy()
}

func ParsePayloadArchivePolicy(value string) (PayloadArchivePolicy, error) {
	policy := defaultPayloadArchivePolicy()
	var fields map[string]common.RawMessage
	if err := common.UnmarshalJsonStr(value, &fields); err != nil || fields == nil {
		return policy, errors.New("payload archive policy must be a JSON object")
	}
	for field, data := range fields {
		switch field {
		case "enabled", "include_error", "skip_binary", "multipart_summary", "strip_base64_media", "sample_percent":
		case "scope":
			if _, err := parsePayloadArchiveScope(data); err != nil {
				return policy, err
			}
			policy.Scope = PayloadArchiveScope{}
		default:
			return policy, errors.New("unknown payload archive policy field")
		}
	}
	if common.UnmarshalJsonStr(value, &policy) != nil {
		return policy, errors.New("invalid payload archive policy field value")
	}
	if policy.SamplePercent < 0 || policy.SamplePercent > 100 {
		return policy, errors.New("sample_percent must be between 0 and 100")
	}
	return policy, nil
}

func parsePayloadArchiveScope(data []byte) (PayloadArchiveScope, error) {
	var scope PayloadArchiveScope
	var fields map[string]common.RawMessage
	if err := common.Unmarshal(data, &fields); err != nil || fields == nil {
		return scope, errors.New("payload archive scope must be a JSON object")
	}
	for name := range fields {
		switch name {
		case "groups", "user_ids", "channel_ids", "models", "exclude_models":
		default:
			return scope, errors.New("unknown payload archive scope field")
		}
	}
	if err := common.Unmarshal(data, &scope); err != nil {
		return scope, errors.New("invalid payload archive scope field value")
	}
	return scope, nil
}

func SetPayloadArchivePolicy(policy PayloadArchivePolicy) {
	payloadArchivePolicy.Store(&policy)
}

type PayloadArchiveConfig struct {
	S3                TaskArtifactStoreConfig
	UsePathStyle      bool
	TempDir           string
	MemoryThreshold   int64
	MaxBodyBytes      int64
	MaxSpillDiskBytes int64
	MaxMemoryBytes    int64
	QueueSize         int
	Workers           int
}

func LoadPayloadArchiveConfig() (PayloadArchiveConfig, error) {
	cfg := PayloadArchiveConfig{
		S3: TaskArtifactStoreConfig{
			Mode: TaskArtifactStoreModeS3, S3Endpoint: os.Getenv("PAYLOAD_S3_ENDPOINT"),
			S3Region: os.Getenv("PAYLOAD_S3_REGION"), S3Bucket: os.Getenv("PAYLOAD_S3_BUCKET"),
			S3AccessKey: os.Getenv("PAYLOAD_S3_ACCESS_KEY"), S3SecretKey: os.Getenv("PAYLOAD_S3_SECRET_KEY"),
			S3Prefix:            common.GetEnvOrDefaultString("PAYLOAD_S3_PREFIX", "payloads"),
			S3PresignTTLSeconds: DefaultTaskArtifactStorePresignTTLSeconds,
		},
		UsePathStyle: common.GetEnvOrDefaultBool("PAYLOAD_S3_USE_PATH_STYLE", false),
		TempDir:      common.GetEnvOrDefaultString("PAYLOAD_TEMP_DIR", os.TempDir()),
		QueueSize:    common.GetEnvOrDefault("PAYLOAD_QUEUE_SIZE", 512),
		Workers:      common.GetEnvOrDefault("PAYLOAD_WORKER_COUNT", 8),
	}
	for _, limit := range []struct {
		name     string
		value    *int64
		fallback int64
	}{
		{"PAYLOAD_MEMORY_THRESHOLD_BYTES", &cfg.MemoryThreshold, 256 << 10},
		{"PAYLOAD_MAX_BODY_BYTES", &cfg.MaxBodyBytes, 50 << 20},
		{"PAYLOAD_MAX_SPILL_DISK_BYTES", &cfg.MaxSpillDiskBytes, 2 << 30},
		{"PAYLOAD_MAX_MEMORY_BYTES", &cfg.MaxMemoryBytes, 128 << 20},
	} {
		value, err := strconv.ParseInt(common.GetEnvOrDefaultString(limit.name, strconv.FormatInt(limit.fallback, 10)), 10, 64)
		if err != nil || value < 0 {
			return cfg, errors.New("invalid " + limit.name)
		}
		*limit.value = value
	}
	if cfg.QueueSize <= 0 || cfg.QueueSize > 65536 || cfg.Workers <= 0 || cfg.Workers > 128 || cfg.MemoryThreshold > cfg.MaxMemoryBytes {
		return cfg, errors.New("invalid payload archive resource limits")
	}
	if cfg.MaxMemoryBytes < PayloadArchiveGzipMemory+PayloadArchiveScratchMemory {
		return cfg, errors.New("PAYLOAD_MAX_MEMORY_BYTES must cover gzip and capture buffers (1122304 bytes)")
	}
	return cfg, ValidateTaskArtifactStoreConfig(cfg.S3)
}
