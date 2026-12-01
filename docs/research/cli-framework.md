# CLI and configuration framework for cost-agent and cost-collector

Status: research, 2026-11-30. All versions and dates are as of this date.

## Question

Which CLI and configuration framework, and which code layout, must `cost-agent` and `cost-collector` share?
The two apps need subcommands, flags, environment variables and (later) config files in one consistent format.

## Answer

Use **`spf13/cobra` + `spf13/pflag`** for both apps. Do not add `spf13/viper`.

- Give each app one `Options` struct with `AddFlags(*pflag.FlagSet)`, `Validate() error` and a `Config()` step that builds the run-time objects.
- Read environment variables with one small helper (`COST_AGENT_*`, `COST_COLLECTOR_*`), so flags win over env.
- Bridge the controller-runtime `zap` flags and `--kubeconfig` into cobra with `pflag.FlagSet.AddGoFlagSet`. A test proves that this works (see [Bridge tests](#bridge-tests)).
- Add a config file later as a typed, strictly decoded YAML file that maps onto the same `Options` struct (cert-manager pattern). Do not add a dynamic key-value store.

[Recommendation](#recommendation) has the details and Go sketches.

## Current state in this repo

- `cmd/cost-agent/main.go` uses stdlib `flag`, plus `zap.Options.BindFlags(flag.CommandLine)`. It reads one env variable (`COST_AGENT_INGEST_TOKEN`) by hand. It has no subcommands. It has no validation (the `--cluster-id` check is commented out).
- `cmd/cost-collector/main.go` uses `github.com/urfave/cli/v3` v3.14.0. It has a `serve` subcommand. Every flag has an explicit `Sources: cli.EnvVars("COST_COLLECTOR_...")`.
- The two apps have different help formats, different flag syntax rules (Go `flag` accepts `-flag`; urfave accepts `--flag`), and different env rules.
- `go.mod` already has `github.com/spf13/pflag v1.0.10` as an indirect dependency (through client-go / controller-runtime).

## Evaluation criteria

1. Subcommand structure.
2. Precedence of flags, env and config file.
3. Help and usage format.
4. Integration with stdlib `flag`, `pflag`, `klog`, `zap` and controller-runtime flags.
5. Testability.
6. Validation.
7. Maintenance status.
8. Fit with the Kubernetes ecosystem.

## Findings per option

### spf13/cobra + spf13/pflag

- Version: cobra v1.10.2, released 2025-12-04 ([releases](https://github.com/spf13/cobra/releases/tag/v1.10.2)). The last commit on the default branch is 2026-07-11 ([commits](https://github.com/spf13/cobra/commits/main)). Release activity is slow but the project is not archived. License Apache-2.0.
- pflag v1.1.0, released 2026-11-06 ([release notes](https://github.com/spf13/pflag/releases/tag/v1.1.0)). It is the first minor release after v1.0.10. The notes say "If you notice anything breaking, it is entirely un-intentional" and recommend a pin to v1.0.10 if something breaks. Let Renovate test this bump separately.
- Dependencies of cobra: `pflag`, `mousetrap`, `go-md2man`, `go.yaml.in/yaml/v3` only ([go.mod](https://github.com/spf13/cobra/blob/main/go.mod)).
- Subcommands: tree of `*cobra.Command`. Persistent flags go to all children ([user guide, "Persistent Flags"](https://github.com/spf13/cobra/blob/main/site/content/user_guide.md#persistent-flags)).
- Hooks: `PersistentPreRunE`, `PreRunE`, `RunE`, `PostRunE` ([user guide, "PreRun and PostRun Hooks"](https://github.com/spf13/cobra/blob/main/site/content/user_guide.md#prerun-and-postrun-hooks)).
- Validation: `MarkFlagRequired`, `MarkFlagsRequiredTogether`, `MarkFlagsMutuallyExclusive` ([user guide, "Required flags", "Flag Groups"](https://github.com/spf13/cobra/blob/main/site/content/user_guide.md#required-flags)). `MarkFlagsRequiredTogether("tls-cert-file", "tls-key-file")` replaces the hand-written TLS check in the collector.
- Env and config: cobra has **no built-in env support**. The user guide points to viper for that ([user guide, "Bind Flags with Config"](https://github.com/spf13/cobra/blob/main/site/content/user_guide.md#bind-flags-with-config)). Kubernetes operators fill this gap with a small helper (Karpenter, ArgoCD; see below).
- Go flag bridge: `pflag.FlagSet.AddGoFlagSet(*flag.FlagSet)` and `AddGoFlag` ([golangflag.go](https://github.com/spf13/pflag/blob/v1.1.0/golangflag.go)). This is the standard path for `zap.Options.BindFlags` and klog flags.
- Testability: build the command in a function, then call `cmd.SetArgs(...)`, `cmd.SetOut(...)`, `cmd.Execute()`. cert-manager does exactly this "in case it does not equal os.Args[:1], e.g., when running tests" ([cert-manager start.go](https://github.com/cert-manager/cert-manager/blob/v1.21.3/cmd/controller/app/start.go)).
- Extras: shell completion and man/markdown doc generation ship with cobra ([user guide](https://github.com/spf13/cobra/blob/main/site/content/user_guide.md)).

### spf13/viper (on top of cobra)

- Version v1.21.0, released 2025-09-08 ([releases](https://github.com/spf13/viper/releases/tag/v1.21.0)). The last push is 2026-01-12. The README asks for "Viper v2 Feedback" ([README](https://github.com/spf13/viper/blob/master/README.md)).
- Keys are always case-insensitive. The README says: "Does Viper support case sensitive keys? tl;dr: No." ([README, FAQ](https://github.com/spf13/viper/blob/master/README.md#does-viper-support-case-sensitive-keys)).
- The global singleton "is generally discouraged as it makes testing harder" and "may be deprecated in the future" ([README, FAQ](https://github.com/spf13/viper/blob/master/README.md#should-viper-be-a-global-singleton-or-passed-around)).
- A Viper instance is not safe for concurrent read and write ([README, FAQ](https://github.com/spf13/viper/blob/master/README.md#is-it-safe-to-concurrently-read-and-write-to-a-viper-instance)).
- It adds `fsnotify`, `afero`, `cast`, `go-toml`, `gotenv`, `locafero`, `mapstructure` ([go.mod](https://github.com/spf13/viper/blob/master/go.mod)).
- Viper reads values by string key (`viper.GetString("x")`). The values do not go into a typed struct unless you also call `Unmarshal`. That works against a typed `Options` struct with `Validate()`.
- Verdict: not needed. Our config is small, and a typed struct plus a 30-line env helper covers it.

### knadh/koanf (viper alternative)

- Version v2.4.1, released 2026-10-18 ([releases](https://github.com/knadh/koanf/releases/tag/v2.4.1)). Active (push 2026-11-19).
- Its README calls it "a cleaner, lighter alternative to spf13/viper ... with far fewer dependencies" ([README](https://github.com/knadh/koanf/blob/master/README.md)). It lists viper problems: forced lower-case keys, large builds, many dependencies, fixed source order ([README, "Alternative to viper"](https://github.com/knadh/koanf/blob/master/README.md#alternative-to-viper)). These are the koanf author's claims, not neutral measurements.
- It does not impose a source order. You `Load()` sources in the order you want ([README, "Order of merge"](https://github.com/knadh/koanf/blob/master/README.md#order-of-merge-and-key-case-sensitivity)).
- Providers exist for `pflag` (`posflag`), stdlib `flag` (`basicflag`) and urfave/cli v3 (`cliflagv3`) ([README, providers table](https://github.com/knadh/koanf/blob/master/README.md#bundled-providers)).
- Verdict: the best choice **if** we later need many config sources (file + env + remote). For one optional YAML file it is still more than we need.

### urfave/cli v3

- Version v3.14.0, released 2026-10-02 ([releases](https://github.com/urfave/cli/releases/tag/v3.14.0)). Very active: v3.12, v3.13 and v3.14 shipped in three weeks of September/October 2026. Only dependency is `testify` (tests) and `yaml` (indirect) ([go.mod](https://github.com/urfave/cli/blob/v3.14.0/go.mod)).
- Env and files are first-class: `Sources: cli.EnvVars(...)`, `cli.Files(...)`. The order in `Sources` is the priority order ([value-sources.md](https://github.com/urfave/cli/blob/v3.14.0/docs/v3/examples/flags/value-sources.md)).
- YAML/TOML/JSON values come from a separate module, `urfave/cli-altsrc/v3`, one key per flag ([value-sources.md, "Values from alternate input sources"](https://github.com/urfave/cli/blob/v3.14.0/docs/v3/examples/flags/value-sources.md)).
- v3 has its own flag parser, not stdlib `flag` ([command_parse.go](https://github.com/urfave/cli/blob/v3.14.0/command_parse.go)).
- Go flag bridge: only `Command.AllowExtFlags = true`. It visits the **global** `flag.CommandLine` only ([command_setup.go, lines 78-87](https://github.com/urfave/cli/blob/v3.14.0/command_setup.go#L78-L87)). The wrapper type `extFlag` returns `TakesValue() == false` and `IsSet() == false` ([flag_ext.go](https://github.com/urfave/cli/blob/v3.14.0/flag_ext.go)).
- Our test shows two real defects with the controller-runtime zap flags (see [Bridge tests](#bridge-tests)).
- Kubernetes fit: about 11 `go.mod` files in the `kubernetes-sigs` org reference urfave/cli, against about 216 for cobra (GitHub code search, 2026-11-30; the count includes indirect requirements, so it is only a rough signal).

### alecthomas/kong

- Version v1.17.0 (tag); last commit 2026-11-28 ([tags](https://github.com/alecthomas/kong/tags)). Active. Only dependencies are test helpers ([go.mod](https://github.com/alecthomas/kong/blob/master/go.mod)).
- Model: the CLI is a Go struct with tags. Tags include `env:"X"` and `envprefix:"X"` ([README, "Supported tags"](https://github.com/alecthomas/kong/blob/master/README.md#supported-tags)).
- Validation: any node can implement `Validate() error` ([README, "Validation"](https://github.com/alecthomas/kong/blob/master/README.md#validation)).
- Config files: `kong.Configuration(loader, paths...)` with JSON built in and YAML/TOML/HCL loaders as separate modules ([README, "Configuration"](https://github.com/alecthomas/kong/blob/master/README.md#configurationloader-paths---load-defaults-from-configuration-files)).
- Hooks: `BeforeApply`, `AfterApply`, and a `Run(...) error` method per command ([README, "Hooks"](https://github.com/alecthomas/kong/blob/master/README.md#hooks-beforereset-beforeresolve-beforeapply-afterapply)).
- Go flag bridge: none. A code search for `"flag"` in kong finds only test files ([search](https://github.com/search?q=repo%3Aalecthomas%2Fkong+%22flag%22&type=code)). To expose `zap.Options` flags you must write a custom `MapperValue` per flag, or copy the zap flag definitions.
- Kubernetes fit: no `go.mod` in the `kubernetes-sigs` org requires kong (GitHub code search, 2026-11-30).
- Kong is the successor of kingpin. The kingpin README says "I no longer use Kingpin personally (I now use kong)" ([kingpin README](https://github.com/alecthomas/kingpin/blob/master/README.md)).
- Verdict: the best ergonomics of all options. The missing `flag.FlagSet` bridge is the deciding cost for a controller-runtime operator.

### k8s.io/component-base

- Used by kube-scheduler, kube-controller-manager and others. Latest tag `v0.38.0-beta.0` ([tags](https://github.com/kubernetes/component-base/tags)).
- `cli.Run(*cobra.Command) int` wraps cobra. It normalizes `_` to `-` in flag names, prints usage only on flag-parse errors, **adds klog logging flags** and calls `logs.InitLogs()` ([cli/run.go](https://github.com/kubernetes/component-base/blob/master/cli/run.go)).
- `cli/flag.NamedFlagSets` groups flags into named sections, and `SetUsageAndHelpFunc` prints help per section ([cli/flag/sectioned.go](https://github.com/kubernetes/component-base/blob/master/cli/flag/sectioned.go)).
- kube-scheduler layout: `options.NewOptions()` → `Flags()` by section → `Validate() []error` → `Config(ctx)` → `Complete()` → `Run(ctx, completedConfig)` ([options.go](https://github.com/kubernetes/kubernetes/blob/master/cmd/kube-scheduler/app/options/options.go), [server.go](https://github.com/kubernetes/kubernetes/blob/master/cmd/kube-scheduler/app/server.go)).
- Dependencies: component-base pulls `klog`, Prometheus, OpenTelemetry, `moby/term` and more ([go.mod](https://github.com/kubernetes/component-base/blob/master/go.mod)).
- Verdict: copy the **pattern** (Options → Validate → Config → Run, named flag sections). Do not import `cli.Run`: it forces klog flags, and our agent logs through zap. Taking `cli/flag` alone is possible (Karpenter and Prometheus operator do), but we do not need it.

### controller-runtime and kubebuilder conventions

- The kubebuilder v4.16.0 scaffold still uses stdlib `flag` + `opts.BindFlags(flag.CommandLine)` + `flag.Parse()` in `cmd/main.go` ([scaffold sample](https://github.com/kubernetes-sigs/kubebuilder/blob/v4.16.0/docs/book/src/getting-started/testdata/project/cmd/main.go)). It has no subcommands and no env support.
- `zap.Options.BindFlags(fs *flag.FlagSet)` takes a stdlib `*flag.FlagSet` ([zap.go, line 255](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/log/zap/zap.go#L255)). It registers `--zap-devel`, `--zap-encoder`, `--zap-log-level`, `--zap-stacktrace-level` and `--zap-time-encoding`.
- `sigs.k8s.io/controller-runtime/pkg/client/config` registers `--kubeconfig` on the **global** `flag.CommandLine` in `init()`. A source comment marks this as a TODO to remove. `config.RegisterFlags(fs)` can register it on another `*flag.FlagSet` ([config.go, lines 41-57](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/client/config/config.go#L41-L57)). Our agent calls `ctrl.GetConfigOrDie()`, so this flag exists today.
- **ComponentConfig (`config/v1alpha1`) status:**
  - Deprecated in controller-runtime **v0.15.0** (2023-05-23). The notes say: "no plans to revive the package, or provide an alternative. Users should migrate to a custom implementation that sets `Manager.Options` directly." ([v0.15.0 release](https://github.com/kubernetes-sigs/controller-runtime/releases/tag/v0.15.0)).
  - **Removed in controller-runtime v0.18.0** (2024-04-24): "Remove deprecated v1alpha1.ControllerManagerConfiguration (#2648)" ([v0.18.0 release](https://github.com/kubernetes-sigs/controller-runtime/releases/tag/v0.18.0), [PR #2648](https://github.com/kubernetes-sigs/controller-runtime/pull/2648), merged 2024-04-18). In v0.17.0 `pkg/config` still had `v1alpha1/`; from v0.18.0 on it has only `controller.go` ([v0.17.0 tree](https://github.com/kubernetes-sigs/controller-runtime/tree/v0.17.0/pkg/config), [v0.25.3 tree](https://github.com/kubernetes-sigs/controller-runtime/tree/v0.25.3/pkg/config)). `Options.AndFrom` went away with it.
  - The tracking issue [#895](https://github.com/kubernetes-sigs/controller-runtime/issues/895) closed 2024-09-21.
  - kubebuilder removed the ComponentConfig scaffold in **v4.0.0** (2024-05-24), PRs #3764 and #3916 ([v4.0.0 release](https://github.com/kubernetes-sigs/kubebuilder/releases/tag/v4.0.0)).
  - Consequence: there is no upstream config-file mechanism for a controller-runtime manager. Each project fills `ctrl.Options` itself.

## What prominent operators do

| Project (version) | CLI library | Env vars | Config file | Logging flags | Source |
|---|---|---|---|---|---|
| cert-manager v1.21.3 | cobra | no general support | yes: typed `ControllerConfiguration` API, loaded in `PreRunE`, then flags re-parsed so they win | component-base logs API | [start.go](https://github.com/cert-manager/cert-manager/blob/v1.21.3/cmd/controller/app/start.go) |
| Karpenter v1.15.1 | stdlib `flag` in a wrapper `FlagSet` | yes: every flag default comes from an env var (`env.WithDefaultString("LOG_LEVEL", "info")`) | no (scheduler config as a string flag) | own `--log-level` | [options.go](https://github.com/kubernetes-sigs/karpenter/blob/v1.15.1/pkg/operator/options/options.go) |
| Cluster API v1.14.4 | `pflag` + `AddGoFlagSet(flag.CommandLine)` | no | no | component-base `logsv1` | [core/main.go](https://github.com/kubernetes-sigs/cluster-api/blob/v1.14.4/core/main.go) |
| Prometheus operator v0.95.2 | stdlib `flag.NewFlagSet` + component-base `cli/flag` types | no | no | own logging config | [cmd/operator/main.go](https://github.com/prometheus-operator/prometheus-operator/blob/v0.95.2/cmd/operator/main.go) |
| external-dns v0.24.0 | kingpin v2, behind a `FlagBinder` interface | via kingpin `Envar` | no | own flags | [binders.go](https://github.com/kubernetes-sigs/external-dns/blob/v0.24.0/internal/flags/binders.go) |
| Argo CD v3.6.3 | cobra | yes: flag defaults from env (`env.StringFromEnv(...)`) | no for controllers | own flags | [argocd_application_controller.go](https://github.com/argoproj/argo-cd/blob/v3.6.3/cmd/argocd-application-controller/commands/argocd_application_controller.go) |

Notes:

- **external-dns** tried cobra and went back. PR [#5836](https://github.com/kubernetes-sigs/external-dns/pull/5836) (merged 2025-09-17) added cobra in parallel with kingpin. PR [#6034](https://github.com/kubernetes-sigs/external-dns/pull/6034) (merged 2025-12-26) removed it. A maintainer wrote that kingpin "was a very deliberate decision", and that they "would be in favor ... to migrate to something that is conceptually similar to kingpin (like its successor for example) and does not require a lot of overhead like cobra does" ([comment](https://github.com/kubernetes-sigs/external-dns/pull/6025#issuecomment-3660438144)). This is one maintainer's view. It is the strongest primary evidence against cobra that we found.
- **Argo CD** ships many components in one binary. `cmd/main.go` selects a cobra root command from `filepath.Base(os.Args[0])` or an env variable ([cmd/main.go](https://github.com/argoproj/argo-cd/blob/v3.6.3/cmd/main.go)). Our image has two separate binaries, so we do not need this. It shows that one cobra tree per component is a common pattern.
- The env-var pattern of Karpenter and Argo CD is the same idea: the flag default comes from the env variable, so a command-line flag always wins. Neither uses viper.
- Evidence is thin for one point: we found no prominent controller-runtime operator that uses urfave/cli or kong.

## Bridge tests

We ran two throw-away programs against the exact versions in our `go.mod` (controller-runtime v0.25.3, urfave/cli v3.14.0, cobra v1.10.2). The programs are not in the repo.

**urfave/cli v3.14.0, `AllowExtFlags: true`, zap flags bound to `flag.CommandLine`:**

```text
args: --zap-log-level=debug --zap-devel
err:  flag needs an argument: --zap-devel        <- bool flag broken
args: --zap-log-level debug
ok:   level=debug
args: --help
GLOBAL OPTIONS:
   (5 empty lines)                               <- zap flags print as blank lines
   --help, -h  show help
```

**cobra v1.10.2, zap flags bound to a separate `*flag.FlagSet`, then `cmd.Flags().AddGoFlagSet(gfs)`:**

```text
args: --zap-log-level=debug --zap-devel                       ok: devel=true level=debug
args: --zap-log-level debug --metrics-bind-address :8080      ok
args: --help
Flags:
  -h, --help                              help for cost-agent
      --metrics-bind-address string       Address of the metrics endpoint. (default "0")
      --zap-devel                         Development Mode defaults(...)
      --zap-encoder encoder               Zap log encoding (one of 'json' or 'console')
      --zap-log-level level               Zap Level to configure the verbosity of logging. ...
      --zap-stacktrace-level level        ...
      --zap-time-encoding time-encoding   ...
```

**cobra + the env helper from the sketch below:**

```text
env COST_AGENT_CLUSTER_ID=env, COST_AGENT_ZAP_DEVEL=true      -> cluster="env" devel=true
env COST_AGENT_CLUSTER_ID=env, args --cluster-id flag         -> cluster="flag"   (flag wins)
env COST_AGENT_ZAP_LOG_LEVEL=loud                             -> error: COST_AGENT_ZAP_LOG_LEVEL: invalid argument "loud" for "--zap-log-level" flag
```

## Comparison

| Criterion | cobra + pflag | urfave/cli v3 | kong | component-base |
|---|---|---|---|---|
| Subcommands | yes | yes | yes (struct tree) | via cobra |
| Env vars | no, ~30-line helper | yes, per flag | yes, tag + prefix | no |
| Config file | no (add typed YAML or koanf) | via `cli-altsrc` | yes, loaders | per-component typed API |
| Typed options struct | yes (`*Var` into struct) | partial (`Destination`) | yes (the struct is the CLI) | yes |
| Go `flag.FlagSet` bridge (zap, kubeconfig) | **yes, `AddGoFlagSet`, works** | global only; **bool flags broken, help blank** | **none** | yes (cobra) |
| Validation | flag groups + own `Validate()` | own code / `Validator` | `Validate()` interface | `Validate() []error` |
| Testability | `SetArgs`, `SetOut` | `Run(ctx, args)` | `kong.New` + `Parse(args)` | as cobra |
| Maintenance | stable; slow releases (last 2025-12) | very active | active | active (k8s release cycle) |
| Kubernetes fit | dominant | rare | none found | Kubernetes core only |
| Help format | Kubernetes-like | own format | own format | sectioned cobra |

## Recommendation

### Framework

Use **cobra v1.10.x + pflag** for both apps. Pin both in `go.mod`; Renovate bumps them.

Reasons:

1. It is the only option where the controller-runtime `zap` flags and `--kubeconfig` work without custom code. We tested this.
2. The help output and flag syntax match `kubectl`, kube-scheduler, cert-manager, Argo CD and Cluster API. Operators of our chart already know it.
3. `pflag` is already in our module graph. cobra adds four small dependencies.
4. cobra flag groups (`MarkFlagsRequiredTogether`) replace hand-written checks.

Accepted costs:

- cobra has no env support. We add one small helper (below), the same idea as Karpenter and Argo CD.
- cobra releases are slow (last release 2025-12-04). The API is stable, and Kubernetes itself depends on it, so the risk is low.
- external-dns maintainers find cobra heavy. For two small binaries this cost is acceptable.

Rejected:

- **urfave/cli v3**: the `AllowExtFlags` bridge breaks `--zap-devel` and blanks the help. A fix needs a custom `cli.Flag` per zap flag.
- **kong**: the best ergonomics, but there is no `flag.FlagSet` bridge and no Kubernetes adoption.
- **viper**: case-insensitive keys, string-keyed access, global state, more dependencies. Not needed.
- **component-base `cli.Run`**: it forces klog flags into an app that logs with zap.

### Conventions for both apps

1. One cobra root command per binary: `cost-agent`, `cost-collector`.
2. Subcommands:
   - `cost-collector serve` (exists), `cost-collector version`.
   - `cost-agent` (root runs the agent, as today) and `cost-agent version`.
3. One `Options` struct per runnable command, in `internal/<app>/options` (or next to `main.go` while it is small). Each has:
   - `NewOptions()` sets defaults.
   - `AddFlags(fs *pflag.FlagSet)` registers flags. It never reads env or files.
   - `Validate() error` returns all errors joined with `errors.Join`.
   - `Config()` builds run-time objects (`ctrl.Options`, `server.Config`). This is the kube-scheduler `Options → Config → Run` split, without the extra `Complete` type until we need it.
4. Precedence: **flag > env > config file > default**.
5. Env names: `<PREFIX>_<FLAG_NAME>` with `-` replaced by `_` and upper case. Prefixes: `COST_AGENT`, `COST_COLLECTOR`. One rule for all flags, so the README table and chart values follow it.
6. Flag names: kebab-case, long form only. Use short forms only for `-h`.
7. Errors: set `SilenceUsage: true` and `SilenceErrors: true` on the root. Print the error once in `main`. Return a non-zero exit code. (component-base `cli.Run` and cert-manager do the same.)
8. Logging: `cost-agent` keeps the controller-runtime `--zap-*` flags. `cost-collector` keeps `--log-level` and `--log-format` (slog). If you want the same flags in both, move the collector to `zap.Options` too; that is a separate decision.
9. Config file (later, when needed): add `--config <path>`. Decode YAML strictly (`sigs.k8s.io/yaml.UnmarshalStrict`) into the same `Options` struct, then apply env and flags on top. This is the cert-manager model ([start.go `loadConfigFromFile`](https://github.com/cert-manager/cert-manager/blob/v1.21.3/cmd/controller/app/start.go)) without a versioned API type. Use koanf with `posflag` only if we need several file formats or remote sources.

### Migration notes

- Today the collector reads `COST_COLLECTOR_ALLOWED_ORIGINS` for the flag `--allowed-origin`. The general rule gives `COST_COLLECTOR_ALLOWED_ORIGIN`. Rename the flag to `--allowed-origins`, or accept both names for one release. Update `values.yaml`, the deployment template and the README table (CLAUDE.md rule).
- The agent reads `COST_AGENT_INGEST_TOKEN` by hand. Add a hidden `--ingest-token` flag so the helper covers it. Keep the Secret as the only source in the chart.
- The agent today accepts `-flag` (one dash) through Go `flag`. pflag also accepts `-flag` only for one-letter flags. Check the chart `args` use `--`.
- Keep `pkg/api/v1` untouched. This change is local to `cmd/` and the chart.

### Sketch: shared env helper

```go
// Package cliutil holds helpers shared by the cost-agent and cost-collector commands.
package cliutil

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/pflag"
)

// BindEnv sets every flag that the command line did not set from the variable PREFIX_FLAG_NAME.
func BindEnv(fs *pflag.FlagSet, prefix string) error {
	var errs []error
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			return
		}
		name := EnvName(prefix, f.Name)
		if v, ok := os.LookupEnv(name); ok {
			if err := fs.Set(f.Name, v); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
	})
	return errors.Join(errs...)
}

// EnvName returns the environment variable name for a flag, for example COST_AGENT_CLUSTER_ID.
func EnvName(prefix, flag string) string {
	return prefix + "_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}
```

Call `BindEnv(cmd.Flags(), prefix)` in the root `PersistentPreRunE`. `cmd.Flags()` includes inherited persistent flags. A `pflag` slice flag parses a comma-separated env value, so `COST_COLLECTOR_ALLOWED_ORIGINS=a.example,b.example` works.

### Sketch: cost-agent

```go
// Package main is the entry point of cost-agent.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/version"
)

const envPrefix = "COST_AGENT"

// Options holds every setting of the cost-agent run command.
type Options struct {
	MetricsAddr      string
	ProbeAddr        string
	LeaderElect      bool
	LeaderElectionNS string
	CollectorURL     string
	ClusterID        string
	IngestToken      string
	ReportInterval   time.Duration
	Zap              zap.Options
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{MetricsAddr: "0", ProbeAddr: ":8081", LeaderElect: true,
		CollectorURL: "http://localhost:8080", ReportInterval: time.Minute}
}

// AddFlags registers the flags of Options, plus the controller-runtime zap and kubeconfig flags.
func (o *Options) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.MetricsAddr, "metrics-bind-address", o.MetricsAddr, "Address of the metrics endpoint. Use 0 to disable it.")
	fs.StringVar(&o.ProbeAddr, "health-probe-bind-address", o.ProbeAddr, "Address of the health probe endpoint.")
	fs.BoolVar(&o.LeaderElect, "leader-elect", o.LeaderElect, "Enable leader election. Only the leader sends reports.")
	fs.StringVar(&o.LeaderElectionNS, "leader-election-namespace", o.LeaderElectionNS, "Namespace of the leader election lease.")
	fs.StringVar(&o.CollectorURL, "collector-url", o.CollectorURL, "Base URL of cost-collector.")
	fs.StringVar(&o.ClusterID, "cluster-id", o.ClusterID, "Unique name of this cluster.")
	fs.StringVar(&o.IngestToken, "ingest-token", o.IngestToken, "Bearer token for the collector. Set it with COST_AGENT_INGEST_TOKEN.")
	_ = fs.MarkHidden("ingest-token")
	fs.DurationVar(&o.ReportInterval, "report-interval", o.ReportInterval, "Interval between two reports.")

	// controller-runtime flags need a stdlib FlagSet; copy them into pflag.
	gfs := flag.NewFlagSet("controller-runtime", flag.ContinueOnError)
	o.Zap.BindFlags(gfs)       // --zap-devel, --zap-log-level, ...
	config.RegisterFlags(gfs)  // --kubeconfig
	fs.AddGoFlagSet(gfs)
}

// Validate returns every problem in Options as one joined error.
func (o *Options) Validate() error {
	var errs []error
	if o.ClusterID == "" {
		errs = append(errs, errors.New("--cluster-id is required"))
	}
	if o.ReportInterval <= 0 {
		errs = append(errs, errors.New("--report-interval must be positive"))
	}
	return errors.Join(errs...)
}

// ManagerOptions converts Options into controller-runtime manager options.
func (o *Options) ManagerOptions() ctrl.Options {
	return ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: o.MetricsAddr},
		HealthProbeBindAddress:  o.ProbeAddr,
		LeaderElection:          o.LeaderElect,
		LeaderElectionID:        "cost-agent.lablabs.io",
		LeaderElectionNamespace: o.LeaderElectionNS,
	}
}

// NewRootCommand builds the cost-agent command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := &cobra.Command{
		Use:           "cost-agent",
		Short:         "Watch cost-relevant objects and push snapshots to cost-collector",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return cliutil.BindEnv(cmd.Flags(), envPrefix)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			ctrl.SetLogger(zap.New(zap.UseFlagOptions(&o.Zap)))
			return runAgent(cmd.Context(), o) // NewManager(o.ManagerOptions()), SetupAll, reporter, health checks, Start
		},
	}
	o.AddFlags(root.Flags()) // local flags: "cost-agent version --help" does not list them
	root.AddCommand(newVersionCommand())
	return root
}

func main() {
	root := NewRootCommand()
	if err := root.ExecuteContext(ctrl.SetupSignalHandler()); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{Use: "version", Short: "Print the version", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		}}
}

// runAgent(ctx, o) holds the body of today's main(): NewManager, SetupAll, reporter, health checks, Start.
```

Notes on the agent sketch:

- The root command runs the agent, so the current chart `args` keep working. Add a subcommand only when a second action exists (for example `cost-agent dump` to print one snapshot). Then move the run logic to a `run` subcommand and keep the root `RunE` as an alias for one release.
- `config.RegisterFlags(gfs)` binds the same package variable that controller-runtime's `init()` already bound on `flag.CommandLine`, so `ctrl.GetConfigOrDie()` sees the value.
- Do not call `fs.AddGoFlagSet(flag.CommandLine)`. In tests it also imports the `-test.*` flags.

### Sketch: cost-collector

```go
// Options holds every setting of the cost-collector serve command.
type Options struct {
	LogLevel        string
	LogFormat       string
	ListenAddress   string
	IngestToken     string
	TLSCertFile     string
	TLSKeyFile      string
	AllowedOrigins  []string
	ShutdownTimeout time.Duration
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{LogLevel: "info", LogFormat: "json", ListenAddress: ":8080", ShutdownTimeout: 15 * time.Second}
}

// AddGlobalFlags registers flags that every subcommand shares.
func (o *Options) AddGlobalFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.LogLevel, "log-level", o.LogLevel, "debug, info, warn or error.")
	fs.StringVar(&o.LogFormat, "log-format", o.LogFormat, "json or text.")
}

// AddServeFlags registers the flags of the serve subcommand.
func (o *Options) AddServeFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.ListenAddress, "listen-address", o.ListenAddress, "Address of the API server.")
	fs.StringVar(&o.IngestToken, "ingest-token", o.IngestToken, "Bearer token that agents must send. Empty disables the check.")
	fs.StringVar(&o.TLSCertFile, "tls-cert-file", o.TLSCertFile, "TLS certificate. Set with --tls-key-file to serve HTTPS and WSS.")
	fs.StringVar(&o.TLSKeyFile, "tls-key-file", o.TLSKeyFile, "TLS private key.")
	fs.StringSliceVar(&o.AllowedOrigins, "allowed-origins", o.AllowedOrigins, "WebSocket origin patterns. Repeat or separate with commas.")
	fs.DurationVar(&o.ShutdownTimeout, "shutdown-timeout", o.ShutdownTimeout, "Graceful shutdown timeout.")
}

// Validate returns every problem in Options as one joined error.
func (o *Options) Validate() error {
	var errs []error
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(o.LogLevel)); err != nil {
		errs = append(errs, fmt.Errorf("invalid --log-level %q: %w", o.LogLevel, err))
	}
	if o.LogFormat != "json" && o.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("invalid --log-format %q", o.LogFormat))
	}
	return errors.Join(errs...)
}

// ServerConfig converts Options into the HTTP server configuration.
func (o *Options) ServerConfig() server.Config {
	return server.Config{IngestToken: o.IngestToken, AllowedOrigins: o.AllowedOrigins}
}

// NewRootCommand builds the cost-collector command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := &cobra.Command{
		Use:           "cost-collector",
		Short:         "Collect, store and analyse cluster inventory sent by cost-agent",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return cliutil.BindEnv(cmd.Flags(), "COST_COLLECTOR")
		},
	}
	o.AddGlobalFlags(root.PersistentFlags())

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP API and WebSocket server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			return runServe(cmd.Context(), o) // body of today's serve()
		},
	}
	o.AddServeFlags(serve.Flags())
	serve.MarkFlagsRequiredTogether("tls-cert-file", "tls-key-file")

	root.AddCommand(serve, newVersionCommand())
	return root
}
```

Test shape (same for both apps):

```go
func TestServeRejectsHalfTLSConfig(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"serve", "--tls-cert-file", "cert.pem"})
	cmd.SetOut(io.Discard)
	err := cmd.ExecuteContext(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tls-key-file") {
		t.Fatalf("Execute() error = %v, want TLS pairing error", err)
	}
}

func TestEnvSetsFlag(t *testing.T) {
	t.Setenv("COST_COLLECTOR_LOG_LEVEL", "loud")
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"serve"})
	if err := cmd.ExecuteContext(context.Background()); err == nil {
		t.Fatal("want invalid --log-level error from env")
	}
}
```

The sketches are not compiled as a whole. The env helper and the `AddGoFlagSet` bridge were compiled and run (see [Bridge tests](#bridge-tests)).

## Open questions

- Must the collector move from slog to the controller-runtime zap flags for one log-flag format? This research does not decide that.
- Does the pflag v1.1.0 bump (2026-11-06) change behavior for our flags? Its notes admit possible unintended breaks. Test it in a separate Renovate PR.
- Do we need a config file at all? No current requirement exists. The design above adds it without new libraries.

## Sources

Framework repos and docs:

- cobra: https://github.com/spf13/cobra, user guide https://github.com/spf13/cobra/blob/main/site/content/user_guide.md, release v1.10.2 https://github.com/spf13/cobra/releases/tag/v1.10.2
- pflag: https://github.com/spf13/pflag/blob/v1.1.0/golangflag.go, release v1.1.0 https://github.com/spf13/pflag/releases/tag/v1.1.0
- viper: https://github.com/spf13/viper/blob/master/README.md, https://github.com/spf13/viper/blob/master/go.mod
- koanf: https://github.com/knadh/koanf/blob/master/README.md
- urfave/cli v3.14.0: https://github.com/urfave/cli/tree/v3.14.0 (files `command_setup.go`, `flag_ext.go`, `docs/v3/examples/flags/value-sources.md`)
- kong: https://github.com/alecthomas/kong/blob/master/README.md
- kingpin status: https://github.com/alecthomas/kingpin/blob/master/README.md
- component-base: https://github.com/kubernetes/component-base/blob/master/cli/run.go, https://github.com/kubernetes/component-base/blob/master/cli/flag/sectioned.go
- kube-scheduler: https://github.com/kubernetes/kubernetes/blob/master/cmd/kube-scheduler/app/options/options.go, https://github.com/kubernetes/kubernetes/blob/master/cmd/kube-scheduler/app/server.go

controller-runtime and kubebuilder:

- zap flags: https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/log/zap/zap.go
- kubeconfig flag: https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/client/config/config.go
- ComponentConfig deprecation: https://github.com/kubernetes-sigs/controller-runtime/releases/tag/v0.15.0
- ComponentConfig removal: https://github.com/kubernetes-sigs/controller-runtime/releases/tag/v0.18.0, https://github.com/kubernetes-sigs/controller-runtime/pull/2648, https://github.com/kubernetes-sigs/controller-runtime/issues/895
- kubebuilder removal: https://github.com/kubernetes-sigs/kubebuilder/releases/tag/v4.0.0
- kubebuilder scaffold: https://github.com/kubernetes-sigs/kubebuilder/blob/v4.16.0/docs/book/src/getting-started/testdata/project/cmd/main.go

Operators:

- cert-manager: https://github.com/cert-manager/cert-manager/blob/v1.21.3/cmd/controller/app/start.go
- Karpenter: https://github.com/kubernetes-sigs/karpenter/blob/v1.15.1/pkg/operator/options/options.go
- Cluster API: https://github.com/kubernetes-sigs/cluster-api/blob/v1.14.4/core/main.go
- Prometheus operator: https://github.com/prometheus-operator/prometheus-operator/blob/v0.95.2/cmd/operator/main.go
- external-dns: https://github.com/kubernetes-sigs/external-dns/blob/v0.24.0/internal/flags/binders.go, PRs https://github.com/kubernetes-sigs/external-dns/pull/5836 and https://github.com/kubernetes-sigs/external-dns/pull/6034, issue https://github.com/kubernetes-sigs/external-dns/issues/5379, maintainer comment https://github.com/kubernetes-sigs/external-dns/pull/6025#issuecomment-3660438144
- Argo CD: https://github.com/argoproj/argo-cd/blob/v3.6.3/cmd/main.go, https://github.com/argoproj/argo-cd/blob/v3.6.3/cmd/argocd-application-controller/commands/argocd_application_controller.go

Adoption counts: GitHub code search, `"<module>" org:kubernetes-sigs filename:go.mod`, run on 2026-11-30.
