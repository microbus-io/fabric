/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

/*
Gencreds creates the NATS credentials of each microservice of an application. It reads the code of the application to find
what each microservice calls and serves, and signs a JWT that permits that and little else. Run it when you deploy the
application.

Usage:

	gencreds --bundle main/main.go --signing-key account.nk --plane microbus --out ./creds
	gencreds --bundle main/main.go --check

The signing key is a file with the seed of the account NKey of your NATS operator. The credentials of a microservice are
written to <hostname>_nats.creds in the output directory. They include a private key, so do not commit them. They are
valid only on the given plane, "microbus" by default, which must be the plane that the application runs on. They never
expire unless you set --expiration. Each run gives every microservice a new user NKey. To keep the same ones between runs,
set --persist-user-nkeys to a directory to store them in.

Review the warnings on stderr before using the credentials. They identify code the tool could not resolve and
permissions it could not grant as written. Depending on what it can resolve, gencreds may grant a broader
permission or omit the grant. Port 666 requires a specific grant.

With --check, gencreds writes nothing and needs no signing key, and exits with a nonzero code if there are warnings. In
either mode, it fails if the permissions of a microservice are too large for a JWT that NATS accepts by default.
*/
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/microbus-io/fabric/cmd/internal/bundle"
	"github.com/nats-io/nkeys"
)

func main() {
	mainGo := flag.String("bundle", "", "path to the main.go of the application")
	check := flag.Bool("check", false, "report the calls that cannot be granted exactly, and exit nonzero if there are any, or if a rule set is too large; nothing is written")
	signingKey := flag.String("signing-key", "", "path to operator's account NKey seed file (private)")
	out := flag.String("out", "./creds", "output directory for <hostname>_nats.creds files")
	plane := flag.String("plane", "microbus", "plane the issued .creds are tied to (default: microbus)")
	rotate := flag.Bool("rotate-user-nkeys", true, "generate fresh user NKeys on every run (default)")
	persist := flag.String("persist-user-nkeys", "", "directory for stable per-service user NKeys (overrides --rotate-user-nkeys)")
	expiration := flag.Duration("expiration", 0, "lifetime of the signed user JWT (e.g. 720h); 0 = no expiration")
	flag.Parse()

	if *mainGo == "" {
		fmt.Fprintln(os.Stderr, "gencreds: --bundle is required")
		os.Exit(1)
	}
	if *signingKey == "" && !*check {
		fmt.Fprintln(os.Stderr, "gencreds: --signing-key is required, other than with --check")
		os.Exit(1)
	}

	cfg := config{
		bundle:     *mainGo,
		check:      *check,
		signingKey: *signingKey,
		out:        *out,
		plane:      *plane,
		rotate:     *rotate,
		persist:    *persist,
		expiration: *expiration,
	}
	if err := run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "gencreds:", err)
		var be *budgetErr
		if errors.As(err, &be) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// config holds the resolved CLI flags. It is the single argument to run() so
// tests can drive the tool without exec'ing the binary.
type config struct {
	bundle     string
	check      bool
	signingKey string
	out        string
	plane      string
	rotate     bool
	persist    string
	expiration time.Duration
}

// planeRE matches the planes that a connector accepts. A plane is a segment of every granted subject, where a wildcard
// would grant the subjects of all planes.
var planeRE = regexp.MustCompile(`^[0-9a-zA-Z]+$`)

func run(cfg config) error {
	if !planeRE.MatchString(cfg.plane) {
		return fmt.Errorf("invalid plane %q: use only letters and digits", cfg.plane)
	}
	app, err := bundle.Resolve(cfg.bundle)
	if err != nil {
		return fmt.Errorf("resolve the application: %w", err)
	}
	warnings := app.Warnings
	rules := map[string][]aclRule{}
	for _, s := range app.Services {
		serviceRules, serviceWarnings, err := scanRules(s)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Hostname, err)
		}
		rules[s.Hostname] = serviceRules
		for _, w := range serviceWarnings {
			warnings = append(warnings, s.Hostname+": "+w)
		}
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "gencreds: warning:", w)
	}
	if cfg.check {
		// Sign with a throwaway key, so that a rule set too large for a JWT fails here too
		throwaway, err := nkeys.CreateAccount()
		if err != nil {
			return err
		}
		checkCfg := cfg
		checkCfg.persist = ""
		checkCfg.rotate = true
		for _, s := range app.Services {
			_, err := signRules(s.Hostname, rules[s.Hostname], throwaway, checkCfg)
			if err != nil {
				return fmt.Errorf("sign %s: %w", s.Hostname, err)
			}
		}
		if len(warnings) > 0 {
			return fmt.Errorf("%d warnings", len(warnings))
		}
		return nil
	}

	accountKP, err := loadAccountKey(cfg.signingKey)
	if err != nil {
		return fmt.Errorf("load signing key: %w", err)
	}
	err = os.MkdirAll(cfg.out, 0o755)
	if err != nil {
		return fmt.Errorf("create out dir: %w", err)
	}
	for _, s := range app.Services {
		creds, err := signRules(s.Hostname, rules[s.Hostname], accountKP, cfg)
		if err != nil {
			return fmt.Errorf("sign %s: %w", s.Hostname, err)
		}
		dst := fmt.Sprintf("%s/%s_nats.creds", cfg.out, s.Hostname)
		err = os.WriteFile(dst, creds, 0o600)
		if err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
	}
	return nil
}
