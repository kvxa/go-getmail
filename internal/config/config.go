package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"

	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/notify"
)

// LoggingConfig configures logrus verbosity.
type LoggingConfig struct {
	Level string
}

// MetricsConfig configures the HTTP metrics and health probe listener.
type MetricsConfig struct {
	ListenAddress string
}

// RollbarConfig configures optional Rollbar error reporting.
type RollbarConfig struct {
	AccessToken string
	Environment string
}

// BrokerConfig configures optional MQTT broker credentials for modernauth XOAUTH2.
type BrokerConfig struct {
	URL      string
	ClientID string
	Username string
	Password string
}

// IMAPServerConfig holds connection and authentication settings for an IMAP endpoint.
type IMAPServerConfig struct {
	Server   string
	Username string
	Password string
	Provider string
	Mailbox  string
}

// EndpointSourceConfig wraps the source IMAP server and optional source-nested search block.
type EndpointSourceConfig struct {
	IMAP   IMAPServerConfig     `mapstructure:"IMAP"`
	Search *filter.SearchConfig `mapstructure:"Search"`
}

// EndpointTargetConfig wraps the target IMAP server configuration.
type EndpointTargetConfig struct {
	IMAP IMAPServerConfig `mapstructure:"IMAP"`
}

// AccountConfig holds raw and resolved per-account settings.
type AccountConfig struct {
	Name                 string
	DeleteSource         *bool
	ArchiveMailbox       *string
	ReconnectDelay       *int
	HandleDelay          *int
	PreserveInternalDate *bool

	Search *filter.SearchConfig
	Filter *filter.FilterConfig

	Source EndpointSourceConfig
	Target EndpointTargetConfig

	// Resolved effective settings populated during LoadFrom.
	EffectiveDeleteSource         bool
	EffectiveArchiveMailbox       string
	EffectiveReconnectDelay       int
	EffectiveHandleDelay          int
	EffectivePreserveInternalDate bool
	EffectiveSearch               *filter.SearchConfig
	EffectiveFilter               *filter.FilterConfig
	CompiledFilter                *filter.Engine `mapstructure:"-"`
}

// Config represents the top-level go-getmail configuration file.
type Config struct {
	DeleteSource         bool
	ArchiveMailbox       string
	ReconnectDelay       int
	HandleDelay          int
	PreserveInternalDate bool

	Search   *filter.SearchConfig
	Filter   *filter.FilterConfig
	Accounts []*AccountConfig

	Logging *LoggingConfig
	Metrics *MetricsConfig
	Rollbar *RollbarConfig
	Notify  *notify.Config
	Broker  *BrokerConfig
}

// Load reads configuration from CLI arg (os.Args[1]) or standard search paths.
func Load() (*Config, error) {
	configFile := ""
	if len(os.Args) > 1 {
		configFile = os.Args[1]
	}
	return LoadFrom(configFile)
}

// LoadFrom loads, normalizes, and validates configuration from a specific path
// (or default search paths when configFile is empty).
func LoadFrom(configFile string) (*Config, error) {
	vpr := viper.New()
	vpr.SetConfigName("go-getmail")
	vpr.SetDefault("DeleteSource", true)
	vpr.SetDefault("ArchiveMailbox", "Archive")
	vpr.SetDefault("ReconnectDelay", 30)
	vpr.SetDefault("HandleDelay", 5)
	vpr.SetDefault("PreserveInternalDate", false)
	vpr.SetDefault("Notify.FailureThreshold", 3)
	vpr.SetDefault("Notify.CooldownSeconds", 1800)

	vpr.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	vpr.AutomaticEnv()
	_ = vpr.BindEnv("DeleteSource", "DELETE_SOURCE")
	_ = vpr.BindEnv("ArchiveMailbox", "ARCHIVE_MAILBOX")
	_ = vpr.BindEnv("ReconnectDelay", "RECONNECT_DELAY")
	_ = vpr.BindEnv("HandleDelay", "HANDLE_DELAY")
	_ = vpr.BindEnv("PreserveInternalDate", "PRESERVE_INTERNAL_DATE")
	_ = vpr.BindEnv("Logging.Level", "LOG_LEVEL")
	_ = vpr.BindEnv("Metrics.ListenAddress", "METRICS_LISTEN_ADDRESS")
	_ = vpr.BindEnv("Notify.FailureThreshold", "NOTIFY_FAILURE_THRESHOLD")
	_ = vpr.BindEnv("Notify.CooldownSeconds", "NOTIFY_COOLDOWN_SECONDS")
	_ = vpr.BindEnv("Notify.DingTalk.WebhookUrl", "DINGTALK_WEBHOOK_URL")
	_ = vpr.BindEnv("Notify.DingTalk.Secret", "DINGTALK_SECRET")
	_ = vpr.BindEnv("Notify.Telegram.BotToken", "TELEGRAM_BOT_TOKEN")
	_ = vpr.BindEnv("Notify.Telegram.ChatId", "TELEGRAM_CHAT_ID")
	_ = vpr.BindEnv("Notify.Telegram.ApiEndpoint", "TELEGRAM_API_ENDPOINT")

	vpr.AddConfigPath("/etc/go-getmail/")
	vpr.AddConfigPath("$HOME/.go-getmail")
	vpr.AddConfigPath("$HOME")
	vpr.AddConfigPath(".")
	if configFile != "" {
		vpr.SetConfigFile(configFile)
	}

	if err := vpr.ReadInConfig(); err != nil {
		return nil, err
	}

	var cfg Config
	if err := vpr.UnmarshalExact(&cfg); err != nil {
		return nil, err
	}

	normalizeOptionalSections(vpr, &cfg)
	if err := resolveAndValidate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func isEnvVarStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isEnvVarPart(b byte) bool {
	return isEnvVarStart(b) || (b >= '0' && b <= '9')
}

func isValidEnvVarName(s string) bool {
	if len(s) == 0 || !isEnvVarStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvVarPart(s[i]) {
			return false
		}
	}
	return true
}

// expandEnvPlaceholders expands ${VAR_NAME} placeholders using environment variables.
// Bare $VAR and standalone $ are left untouched so literal $ characters in passwords
// are preserved. Use $${VAR_NAME} to represent a literal ${VAR_NAME}.
func expandEnvPlaceholders(field, value string) (string, error) {
	if !strings.Contains(value, "${") {
		return value, nil
	}

	var b strings.Builder
	b.Grow(len(value))

	for i := 0; i < len(value); {
		if value[i] == '$' {
			if i+2 < len(value) && value[i+1] == '$' && value[i+2] == '{' {
				b.WriteString("${")
				i += 3
				continue
			}
			if i+1 < len(value) && value[i+1] == '{' {
				if end := strings.IndexByte(value[i+2:], '}'); end >= 0 {
					name := value[i+2 : i+2+end]
					if isValidEnvVarName(name) {
						envVal, ok := os.LookupEnv(name)
						if !ok {
							return "", fmt.Errorf("%s: environment variable %q is not set", field, name)
						}
						if envVal == "" {
							return "", fmt.Errorf("%s: environment variable %q is empty", field, name)
						}
						b.WriteString(envVal)
						i += 2 + end + 1
						continue
					}
				}
			}
		}
		b.WriteByte(value[i])
		i++
	}

	return b.String(), nil
}

func expandField(field string, target *string) error {
	expanded, err := expandEnvPlaceholders(field, *target)
	if err != nil {
		return err
	}
	*target = expanded
	return nil
}

func expandIMAPConfig(prefix string, imap *IMAPServerConfig) error {
	fields := []struct {
		name string
		ptr  *string
	}{
		{prefix + ".Server", &imap.Server},
		{prefix + ".Username", &imap.Username},
		{prefix + ".Password", &imap.Password},
		{prefix + ".Mailbox", &imap.Mailbox},
	}
	for _, f := range fields {
		if err := expandField(f.name, f.ptr); err != nil {
			return err
		}
	}
	return nil
}

func expandConfigEnvPlaceholders(cfg *Config) error {
	for i, acc := range cfg.Accounts {
		name := acc.Name
		if name == "" {
			name = fmt.Sprintf("account-%d", i+1)
		}
		if err := expandIMAPConfig(fmt.Sprintf("account %q Source.IMAP", name), &acc.Source.IMAP); err != nil {
			return err
		}
		if err := expandIMAPConfig(fmt.Sprintf("account %q Target.IMAP", name), &acc.Target.IMAP); err != nil {
			return err
		}
	}

	if cfg.Broker != nil {
		for _, f := range []struct {
			name string
			ptr  *string
		}{
			{"Broker.URL", &cfg.Broker.URL},
			{"Broker.ClientID", &cfg.Broker.ClientID},
			{"Broker.Username", &cfg.Broker.Username},
			{"Broker.Password", &cfg.Broker.Password},
		} {
			if err := expandField(f.name, f.ptr); err != nil {
				return err
			}
		}
	}

	if cfg.Rollbar != nil {
		for _, f := range []struct {
			name string
			ptr  *string
		}{
			{"Rollbar.AccessToken", &cfg.Rollbar.AccessToken},
			{"Rollbar.Environment", &cfg.Rollbar.Environment},
		} {
			if err := expandField(f.name, f.ptr); err != nil {
				return err
			}
		}
	}

	if cfg.Notify != nil {
		if cfg.Notify.DingTalk != nil {
			for _, f := range []struct {
				name   string
				envKey string
				ptr    *string
			}{
				{"Notify.DingTalk.WebhookUrl", "DINGTALK_WEBHOOK_URL", &cfg.Notify.DingTalk.WebhookUrl},
				{"Notify.DingTalk.Secret", "DINGTALK_SECRET", &cfg.Notify.DingTalk.Secret},
			} {
				if _, fromEnv := os.LookupEnv(f.envKey); !fromEnv {
					if err := expandField(f.name, f.ptr); err != nil {
						return err
					}
				}
			}
		}
		if cfg.Notify.Telegram != nil {
			for _, f := range []struct {
				name   string
				envKey string
				ptr    *string
			}{
				{"Notify.Telegram.BotToken", "TELEGRAM_BOT_TOKEN", &cfg.Notify.Telegram.BotToken},
				{"Notify.Telegram.ChatId", "TELEGRAM_CHAT_ID", &cfg.Notify.Telegram.ChatId},
				{"Notify.Telegram.ApiEndpoint", "TELEGRAM_API_ENDPOINT", &cfg.Notify.Telegram.ApiEndpoint},
			} {
				if _, fromEnv := os.LookupEnv(f.envKey); !fromEnv {
					if err := expandField(f.name, f.ptr); err != nil {
						return err
					}
				}
			}
		}
	}

	return nil
}

func normalizeOptionalSections(vpr *viper.Viper, cfg *Config) {
	if logLevel := vpr.GetString("Logging.Level"); logLevel != "" {
		if cfg.Logging == nil {
			cfg.Logging = &LoggingConfig{}
		}
		cfg.Logging.Level = logLevel
	}
	if listenAddr := vpr.GetString("Metrics.ListenAddress"); listenAddr != "" {
		if cfg.Metrics == nil {
			cfg.Metrics = &MetricsConfig{}
		}
		cfg.Metrics.ListenAddress = listenAddr
	}

	dingTalkWebhook := vpr.GetString("Notify.DingTalk.WebhookUrl")
	dingTalkSecret := vpr.GetString("Notify.DingTalk.Secret")
	telegramBotToken := vpr.GetString("Notify.Telegram.BotToken")
	telegramChatId := vpr.GetString("Notify.Telegram.ChatId")
	telegramApiEndpoint := vpr.GetString("Notify.Telegram.ApiEndpoint")

	if cfg.Notify == nil &&
		(dingTalkWebhook != "" || dingTalkSecret != "" ||
			telegramBotToken != "" || telegramChatId != "" || telegramApiEndpoint != "") {
		cfg.Notify = &notify.Config{}
	}
	if cfg.Notify == nil {
		return
	}

	cfg.Notify.FailureThreshold = vpr.GetInt("Notify.FailureThreshold")
	cfg.Notify.CooldownSeconds = vpr.GetInt("Notify.CooldownSeconds")

	if dingTalkWebhook != "" || dingTalkSecret != "" {
		cfg.Notify.DingTalk = &notify.DingTalkConfig{
			WebhookUrl: dingTalkWebhook,
			Secret:     dingTalkSecret,
		}
	}
	if telegramBotToken != "" || telegramChatId != "" || telegramApiEndpoint != "" {
		cfg.Notify.Telegram = &notify.TelegramConfig{
			BotToken:    telegramBotToken,
			ChatId:      telegramChatId,
			ApiEndpoint: telegramApiEndpoint,
		}
	}
}

func resolveAndValidate(cfg *Config) error {
	if err := expandConfigEnvPlaceholders(cfg); err != nil {
		return err
	}
	if err := cfg.Search.Validate(); err != nil {
		return fmt.Errorf("global %w", err)
	}
	if _, err := filter.NewEngine(cfg.Filter); err != nil {
		return fmt.Errorf("global %w", err)
	}

	for i, acc := range cfg.Accounts {
		if acc.Name == "" {
			acc.Name = fmt.Sprintf("account-%d", i+1)
		}

		if acc.DeleteSource != nil {
			acc.EffectiveDeleteSource = *acc.DeleteSource
		} else {
			acc.EffectiveDeleteSource = cfg.DeleteSource
		}

		if acc.ArchiveMailbox != nil {
			acc.EffectiveArchiveMailbox = *acc.ArchiveMailbox
		} else {
			acc.EffectiveArchiveMailbox = cfg.ArchiveMailbox
		}

		if acc.ReconnectDelay != nil {
			acc.EffectiveReconnectDelay = *acc.ReconnectDelay
		} else {
			acc.EffectiveReconnectDelay = cfg.ReconnectDelay
		}

		if acc.HandleDelay != nil {
			acc.EffectiveHandleDelay = *acc.HandleDelay
		} else {
			acc.EffectiveHandleDelay = cfg.HandleDelay
		}

		if acc.PreserveInternalDate != nil {
			acc.EffectivePreserveInternalDate = *acc.PreserveInternalDate
		} else {
			acc.EffectivePreserveInternalDate = cfg.PreserveInternalDate
		}

		switch {
		case acc.Search != nil:
			acc.EffectiveSearch = acc.Search
		case acc.Source.Search != nil:
			acc.EffectiveSearch = acc.Source.Search
		default:
			acc.EffectiveSearch = cfg.Search
		}
		if err := acc.EffectiveSearch.Validate(); err != nil {
			return fmt.Errorf("account %q: %w", acc.Name, err)
		}

		if acc.Filter != nil {
			acc.EffectiveFilter = acc.Filter
		} else {
			acc.EffectiveFilter = cfg.Filter
		}
		engine, err := filter.NewEngine(acc.EffectiveFilter)
		if err != nil {
			return fmt.Errorf("account %q: %w", acc.Name, err)
		}
		acc.CompiledFilter = engine
	}

	return nil
}
