// Package kingbase implements a golang-migrate driver for KingbaseES using the go-kingbase pure-Go client.
package kingbase

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	kb "github.com/cocosip/go-kingbase"
)

// DefaultMigrationsTable is the default migration state table.
const DefaultMigrationsTable = "schema_migrations"

const (
	settingOff    = "off"
	modePG        = "pg"
	modeOracle    = "oracle"
	modeMySQL     = "mysql"
	modeSQLServer = "sqlserver"
)

// Config configures a driver. A nil Config selects defaults.
type Config struct {
	MigrationsTable string
	// StatementTimeout bounds each operation, including an entire migration file.
	StatementTimeout time.Duration
}

type capabilities struct {
	mode            string
	standardStrings bool
}

func scriptCapabilities(mode, standard, encoding string) (capabilities, error) {
	if encoding != "UTF8" {
		return capabilities{}, fmt.Errorf("kingbase: SQL preflight requires client_encoding UTF8")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case modePG, modeOracle, modeMySQL, modeSQLServer:
	default:
		return capabilities{}, fmt.Errorf("kingbase: unsupported database_mode %q", mode)
	}
	if standard != "on" && standard != settingOff {
		return capabilities{}, fmt.Errorf("kingbase: unknown string escaping setting")
	}
	return capabilities{mode: mode, standardStrings: standard == "on"}, nil
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

func prepareConfig(input *Config) (Config, error) {
	var config Config
	if input != nil {
		config = *input
	}
	if config.MigrationsTable == "" {
		config.MigrationsTable = DefaultMigrationsTable
	}
	if len(config.MigrationsTable) > 63 || !identifierPattern.MatchString(config.MigrationsTable) {
		return Config{}, fmt.Errorf("kingbase: migrations table must be an ASCII identifier of at most 63 bytes")
	}
	if config.StatementTimeout < 0 {
		return Config{}, fmt.Errorf("kingbase: statement timeout cannot be negative")
	}
	return config, nil
}

func parseURL(raw string) (*kb.Config, *Config, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "kingbase" || u.Fragment != "" || u.Opaque != "" {
		return nil, nil, fmt.Errorf("kingbase: invalid database URL")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, nil, fmt.Errorf("kingbase: invalid URL query")
	}
	config := Config{}
	seenOptions := make(map[string]bool)
	for key, values := range query {
		if len(values) != 1 {
			return nil, nil, fmt.Errorf("kingbase: duplicate connection option")
		}
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-") {
			if seenOptions[lower] {
				return nil, nil, fmt.Errorf("kingbase: duplicate connection option")
			}
			seenOptions[lower] = true
			if err := migrationOption(&config, lower, values[0]); err != nil {
				return nil, nil, err
			}
		}
	}
	normalized, err := prepareConfig(&config)
	if err != nil {
		return nil, nil, err
	}
	u.RawQuery = stripMigrationOptions(u.RawQuery)
	native, err := kb.ParseConfig(u.String())
	if err != nil {
		// Native parse errors can retain query passwords even after userinfo redaction.
		return nil, nil, fmt.Errorf("kingbase: invalid native connection configuration")
	}
	if native.WireProtocol != kb.WirePG {
		return nil, nil, fmt.Errorf("kingbase: only the Kingbase PG wire protocol is supported")
	}
	if native.TargetSessionAttrs == kb.TargetSessionReadOnly {
		return nil, nil, fmt.Errorf("kingbase: migrations require a writable primary session")
	}
	return native, &normalized, nil
}

// stripMigrationOptions removes x-* query segments without re-encoding or
// reordering the remaining native options.
func stripMigrationOptions(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	segments := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(segments))
	for _, segment := range segments {
		rawKey := segment
		if i := strings.IndexByte(rawKey, '='); i >= 0 {
			rawKey = rawKey[:i]
		}
		key, err := url.QueryUnescape(rawKey)
		if err == nil && strings.HasPrefix(strings.ToLower(key), "x-") {
			continue
		}
		kept = append(kept, segment)
	}
	return strings.Join(kept, "&")
}

func migrationOption(config *Config, key, value string) error {
	if value == "" {
		return fmt.Errorf("kingbase: migration options require a nonempty value")
	}
	switch key {
	case "x-migrations-table":
		config.MigrationsTable = value
	case "x-statement-timeout":
		millis, err := strconv.ParseInt(value, 10, 64)
		if err != nil || millis <= 0 || millis > int64((1<<63-1)/time.Millisecond) {
			return fmt.Errorf("kingbase: statement timeout must be positive milliseconds within time.Duration range")
		}
		config.StatementTimeout = time.Duration(millis) * time.Millisecond
	default:
		return fmt.Errorf("kingbase: unknown migration option %q", key)
	}
	return nil
}
