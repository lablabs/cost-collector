package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/identity"
)

// devOnly starts the help text of the development commands.
const devOnly = "For development and tests only."

// JWKSGenerateOptions holds the settings of the jwks generate subcommand.
type JWKSGenerateOptions struct {
	Alg        string
	Kid        string
	PrivateOut string
	PublicOut  string
	Append     bool
}

// AddFlags registers the flags of the jwks generate subcommand.
func (o *JWKSGenerateOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.Alg, "alg", o.Alg, "Key algorithm: ES256, EdDSA or RS256.")
	fs.StringVar(&o.Kid, "kid", o.Kid, "Key ID. Default: 16 random hex characters.")
	fs.StringVar(&o.PrivateOut, "private-out", o.PrivateOut, "Path of the private JWK set file, mode 0600 (required).")
	fs.StringVar(&o.PublicOut, "public-out", o.PublicOut, "Path of the public JWK set file (required).")
	fs.BoolVar(&o.Append, "append", o.Append, "Add the new key to the existing files instead of replacing them.")
}

// Validate returns all problems in JWKSGenerateOptions as one joined error.
func (o *JWKSGenerateOptions) Validate() error {
	var errs []error
	if !slices.Contains([]string{"ES256", "EdDSA", "RS256"}, o.Alg) {
		errs = append(errs, fmt.Errorf("invalid --alg %q: use ES256, EdDSA or RS256", o.Alg))
	}
	if o.PrivateOut == "" {
		errs = append(errs, errors.New("--private-out is required"))
	}
	if o.PublicOut == "" {
		errs = append(errs, errors.New("--public-out is required"))
	}
	return errors.Join(errs...)
}

// newJWKSCommand builds the jwks parent command with the generate child.
func newJWKSCommand() *cobra.Command {
	parent := &cobra.Command{Use: "jwks", Short: "Manage JWK sets for development and tests"}
	o := &JWKSGenerateOptions{Alg: "ES256"}
	gen := &cobra.Command{
		Use:   "generate",
		Short: "Generate a signing key and write the private and public JWK set files",
		Long: devOnly + "\nGenerate a signing key. Write the private JWK set to --private-out and the public JWK set\n" +
			"to --public-out. Use --append to add a key to existing files, for example to test a key rotation.\n\n" +
			cliutil.EnvUsage(EnvPrefix, "alg"),
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			return o.run()
		},
	}
	o.AddFlags(gen.Flags())
	parent.AddCommand(gen)
	return parent
}

// run generates the key and writes both files.
func (o *JWKSGenerateOptions) run() error {
	kid := o.Kid
	if kid == "" {
		var err error
		if kid, err = randomHex(8); err != nil {
			return err
		}
	}
	key, err := auth.GenerateKey(o.Alg, kid)
	if err != nil {
		return err
	}
	set := jwk.NewSet()
	if o.Append {
		if set, err = readSetFile(o.PrivateOut); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err != nil {
			set = jwk.NewSet()
		}
	}
	for i := 0; i < set.Len(); i++ {
		if k, _ := set.Key(i); k != nil {
			if existing, _ := k.KeyID(); existing == kid {
				return fmt.Errorf("the private file already has a key with kid %q", kid)
			}
		}
	}
	if err := set.AddKey(key); err != nil {
		return fmt.Errorf("add key: %w", err)
	}
	pub, err := auth.PublicSet(set)
	if err != nil {
		return fmt.Errorf("make public set: %w", err)
	}
	if err := writeSetFile(o.PrivateOut, set, 0o600); err != nil {
		return err
	}
	return writeSetFile(o.PublicOut, pub, 0o644)
}

// TokenSignOptions holds the settings of the token sign subcommand.
type TokenSignOptions struct {
	JWKS        string
	Kid         string
	TenantIDs   []string
	Role        string
	TTL         time.Duration
	Issuer      string
	Audience    string
	Subject     string
	TenantClaim string
	RoleClaim   string
	Claims      []string
}

// AddFlags registers the flags of the token sign subcommand.
func (o *TokenSignOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.JWKS, "jwks", o.JWKS, "Path of the private JWK set file (required).")
	fs.StringVar(&o.Kid, "kid", o.Kid, "Key ID to sign with. Default: the first key of the set.")
	fs.StringArrayVar(&o.TenantIDs, "tenant-id", o.TenantIDs, "Tenant ID to put in the token (required). Repeat the flag for a token with many tenants.")
	fs.StringVar(&o.Role, "role", o.Role, "Value of the role claim.")
	fs.DurationVar(&o.TTL, "ttl", o.TTL, "Token lifetime. It must be more than 0.")
	fs.StringVar(&o.Issuer, "issuer", o.Issuer, "iss claim. Empty means no claim.")
	fs.StringVar(&o.Audience, "audience", o.Audience, "aud claim. Empty means no claim.")
	fs.StringVar(&o.Subject, "subject", o.Subject, "sub claim. Empty means no claim.")
	fs.StringVar(&o.TenantClaim, "tenant-claim", o.TenantClaim, "Name of the tenant claim.")
	fs.StringVar(&o.RoleClaim, "role-claim", o.RoleClaim, "Name of the role claim.")
	fs.StringArrayVar(&o.Claims, "claim", o.Claims, "Extra claim as key=value. The value is a string. Repeat the flag for more claims.")
}

// Validate returns all problems in TokenSignOptions as one joined error.
func (o *TokenSignOptions) Validate() error {
	var errs []error
	if o.JWKS == "" {
		errs = append(errs, errors.New("--jwks is required"))
	}
	if len(o.TenantIDs) == 0 {
		errs = append(errs, errors.New("--tenant-id is required"))
	}
	for _, id := range o.TenantIDs {
		if err := identity.ValidSubjectToken("tenant_id", id); err != nil {
			errs = append(errs, fmt.Errorf("invalid --tenant-id: %w", err))
		}
	}
	if o.TTL <= 0 {
		errs = append(errs, errors.New("--ttl must be more than 0"))
	}
	if o.TenantClaim == "" {
		errs = append(errs, errors.New("--tenant-claim must not be empty"))
	}
	if o.RoleClaim == "" {
		errs = append(errs, errors.New("--role-claim must not be empty"))
	}
	if o.TenantClaim != "" && o.TenantClaim == o.RoleClaim {
		errs = append(errs, errors.New("--tenant-claim and --role-claim must have different names"))
	}
	if o.Role == "" {
		errs = append(errs, errors.New("--role must not be empty"))
	}
	for _, c := range o.Claims {
		if k, _, ok := strings.Cut(c, "="); !ok || k == "" {
			errs = append(errs, fmt.Errorf("invalid --claim %q: use key=value", c))
		}
	}
	return errors.Join(errs...)
}

// newTokenCommand builds the token parent command with the sign child.
func newTokenCommand() *cobra.Command {
	parent := &cobra.Command{Use: "token", Short: "Make tokens for development and tests"}
	o := &TokenSignOptions{Role: "cost-agent", TTL: 8760 * time.Hour, TenantClaim: "tenant_id", RoleClaim: "role"}
	sign := &cobra.Command{
		Use:   "sign",
		Short: "Print a signed JWT for a tenant",
		Long: devOnly + "\nSign a JWT with a key of the private JWK set and print only the token.\n" +
			"The token always has iat, exp and a random jti.\n\n" + cliutil.EnvUsage(EnvPrefix, "tenant-id"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			token, err := o.run()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), token)
			return err
		},
	}
	o.AddFlags(sign.Flags())
	parent.AddCommand(sign)
	return parent
}

// run signs the token.
func (o *TokenSignOptions) run() (string, error) {
	set, err := readSetFile(o.JWKS)
	if err != nil {
		return "", err
	}
	key, err := pickKey(set, o.Kid)
	if err != nil {
		return "", err
	}
	jti, err := randomHex(16)
	if err != nil {
		return "", err
	}
	claims := map[string]any{}
	for _, c := range o.Claims {
		k, v, _ := strings.Cut(c, "=")
		claims[k] = v
	}
	now := time.Now()
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(o.TTL).Unix()
	claims["jti"] = jti
	if len(o.TenantIDs) == 1 {
		claims[o.TenantClaim] = o.TenantIDs[0]
	} else {
		claims[o.TenantClaim] = o.TenantIDs
	}
	claims[o.RoleClaim] = o.Role
	for name, v := range map[string]string{"iss": o.Issuer, "aud": o.Audience, "sub": o.Subject} {
		if v != "" {
			claims[name] = v
		}
	}
	return auth.Sign(key, claims)
}

// pickKey returns the key with the kid, or the first key when kid is empty.
func pickKey(set jwk.Set, kid string) (jwk.Key, error) {
	if set.Len() == 0 {
		return nil, errors.New("the JWK set has no keys")
	}
	for i := 0; i < set.Len(); i++ {
		k, _ := set.Key(i)
		if got, _ := k.KeyID(); kid == "" || got == kid {
			return k, nil
		}
	}
	return nil, fmt.Errorf("no key with kid %q in the JWK set", kid)
}

// readSetFile reads and parses a JWK set file.
func readSetFile(path string) (jwk.Set, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The operator sets the path with a flag.
	if err != nil {
		return nil, err
	}
	set, err := jwk.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse JWK set %s: %w", path, err)
	}
	return set, nil
}

// writeSetFile writes set as indented JSON to a temp file with the mode, then renames it over path.
func writeSetFile(path string, set jwk.Set, mode os.FileMode) error {
	data, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return fmt.Errorf("encode JWK set: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".jwks-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // No-op after a successful rename.
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// randomHex returns 2*n random hex characters.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
