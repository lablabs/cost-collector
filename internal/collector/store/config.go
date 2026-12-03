// Package store holds the ClickHouse storage of cost-collector.
package store

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/spf13/pflag"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Options holds the raw ClickHouse flag values.
type Options struct {
	URL          string
	Database     string
	Username     string
	UsernameFile string
	Password     string
	PasswordFile string
}

// Config is the parsed connection setting, with the credentials read.
type Config struct {
	Protocol clickhouse.Protocol
	Addr     string
	Secure   bool
	Database string
	Username string
	Password string
}

// NewOptions returns Options with the default values.
func NewOptions() Options { return Options{Database: "k8s_cost"} }

// AddFlags registers the ClickHouse flags.
func (o *Options) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.URL, "clickhouse-url", o.URL,
		"ClickHouse URL: clickhouse://host:9000, clickhouses://host:9440 (TLS), http://host:8123 or https://host:8443. "+
			"No user info, no path, no query. Empty disables storage.")
	fs.StringVar(&o.Database, "clickhouse-database", o.Database,
		"Database of the tables. A ClickHouse identifier: [A-Za-z_][A-Za-z0-9_]*.")
	fs.StringVar(&o.Username, "clickhouse-username", o.Username, "ClickHouse user name.")
	fs.StringVar(&o.UsernameFile, "clickhouse-username-file", o.UsernameFile, "File with the ClickHouse user name.")
	fs.StringVar(&o.Password, "clickhouse-password", o.Password,
		"ClickHouse password. For local use; prefer the environment variable or the file.")
	fs.StringVar(&o.PasswordFile, "clickhouse-password-file", o.PasswordFile, "File with the ClickHouse password.")
}

// Enabled reports whether a ClickHouse URL is set.
func (o *Options) Enabled() bool { return o.URL != "" }

// Validate returns all problems in the options. Errors never show the credentials.
func (o *Options) Validate() []error {
	var errs []error
	if o.URL != "" {
		if err := checkURL(o.URL); err != nil {
			errs = append(errs, err)
		}
	} else {
		for _, c := range []struct{ flag, value string }{
			{"--clickhouse-username", o.Username}, {"--clickhouse-username-file", o.UsernameFile},
			{"--clickhouse-password", o.Password}, {"--clickhouse-password-file", o.PasswordFile},
		} {
			if c.value != "" {
				errs = append(errs, fmt.Errorf("%s needs --clickhouse-url", c.flag))
			}
		}
	}
	if o.Username != "" && o.UsernameFile != "" {
		errs = append(errs, errors.New("use only one of --clickhouse-username and --clickhouse-username-file"))
	}
	if o.Password != "" && o.PasswordFile != "" {
		errs = append(errs, errors.New("use only one of --clickhouse-password and --clickhouse-password-file"))
	}
	if !identifier.MatchString(o.Database) {
		errs = append(errs, fmt.Errorf("invalid --clickhouse-database %q: use [A-Za-z_][A-Za-z0-9_]*", o.Database))
	}
	return errs
}

// checkURL checks the URL form. Its errors show the redacted URL only.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("invalid --clickhouse-url: cannot parse the URL")
	}
	if u.User != nil {
		// The user name is a credential too, so the message shows no part of the URL.
		return errors.New("invalid --clickhouse-url: remove the user info; use --clickhouse-username and --clickhouse-password-file")
	}
	const use = "use clickhouse://, clickhouses://, http:// or https:// with host and port, and without credentials, path or query"
	switch u.Scheme {
	case "clickhouse", "clickhouses", "http", "https":
	default:
		return fmt.Errorf("invalid --clickhouse-url %q: %s", u.Redacted(), use)
	}
	if u.Hostname() == "" || u.Port() == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("invalid --clickhouse-url %q: %s", u.Redacted(), use)
	}
	return nil
}

// Config parses the URL and reads the credential files. Call it after Validate.
func (o *Options) Config() (Config, error) {
	u, err := url.Parse(o.URL)
	if err != nil {
		return Config{}, errors.New("invalid --clickhouse-url: cannot parse the URL")
	}
	c := Config{Addr: u.Host, Database: o.Database, Username: o.Username, Password: o.Password}
	switch u.Scheme {
	case "clickhouse":
		c.Protocol = clickhouse.Native
	case "clickhouses":
		c.Protocol, c.Secure = clickhouse.Native, true
	case "http":
		c.Protocol = clickhouse.HTTP
	case "https":
		c.Protocol, c.Secure = clickhouse.HTTP, true
	default:
		return Config{}, fmt.Errorf("invalid --clickhouse-url %q: unknown scheme", u.Redacted())
	}
	if o.UsernameFile != "" {
		if c.Username, err = readValue("--clickhouse-username-file", o.UsernameFile); err != nil {
			return Config{}, err
		}
	}
	if o.PasswordFile != "" {
		if c.Password, err = readValue("--clickhouse-password-file", o.PasswordFile); err != nil {
			return Config{}, err
		}
	}
	return c, nil
}

// Host returns the address without the credentials, for logs.
func (c Config) Host() string { return c.Addr }

// readValue reads a file and removes one trailing line end. An empty value is an error.
func readValue(flag, path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // The operator sets the path with a flag.
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", flag, err)
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if s == "" {
		return "", fmt.Errorf("%s is empty", flag)
	}
	return s, nil
}
