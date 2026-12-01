package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"
)

// Options holds all settings of cost-collector.
type Options struct {
	LogLevel        string
	LogFormat       string
	ListenAddress   string
	ShutdownTimeout time.Duration
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{
		LogLevel:        "info",
		LogFormat:       "json",
		ListenAddress:   ":8080",
		ShutdownTimeout: 15 * time.Second,
	}
}

// AddGlobalFlags registers the flags that all subcommands share.
func (o *Options) AddGlobalFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.LogLevel, "log-level", o.LogLevel, "Log level: debug, info, warn or error.")
	fs.StringVar(&o.LogFormat, "log-format", o.LogFormat, "Log format: json or text.")
}

// AddServeFlags registers the flags of the serve subcommand.
func (o *Options) AddServeFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.ListenAddress, "listen-address", o.ListenAddress, "Address of the HTTP server.")
	fs.DurationVar(&o.ShutdownTimeout, "shutdown-timeout", o.ShutdownTimeout, "Graceful shutdown timeout.")
}

// Validate returns all problems in Options as one joined error.
func (o *Options) Validate() error {
	var errs []error
	if _, err := o.slogLevel(); err != nil {
		errs = append(errs, err)
	}
	if o.LogFormat != "json" && o.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("invalid --log-format %q: use json or text", o.LogFormat))
	}
	if o.ListenAddress == "" {
		errs = append(errs, errors.New("--listen-address must not be empty"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--shutdown-timeout must be positive"))
	}
	return errors.Join(errs...)
}

// Logger builds the logger from the log options. Call it after Validate.
func (o *Options) Logger() logr.Logger {
	lvl, _ := o.slogLevel()
	opts := &slog.HandlerOptions{Level: lvl}
	var h slog.Handler = slog.NewJSONHandler(os.Stderr, opts)
	if o.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return logr.FromSlogHandler(h)
}

func (o *Options) slogLevel() (slog.Level, error) {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(o.LogLevel)); err != nil {
		return lvl, fmt.Errorf("invalid --log-level %q: use debug, info, warn or error", o.LogLevel)
	}
	return lvl, nil
}
