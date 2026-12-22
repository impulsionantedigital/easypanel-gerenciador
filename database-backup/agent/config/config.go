// Package config parses the backup agent's environment variables.
package config

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
)

type DBConn struct {
	Name      string
	Type      protocol.DBType
	Host      string
	Port      int
	User      string
	Password  string
	Databases []string // ["*"] = all
}

type Config struct {
	CentralURL, Token string
	S3                s3store.Config
	MaxConcurrent     int
	// AllowInsecureCentral permits an http:// CENTRAL_URL for non-loopback hosts.
	AllowInsecureCentral bool
	Conns                []DBConn
}

var nameRe = regexp.MustCompile(`^DB_(\d+)_NAME=`)

// Load builds the config from env (lookup) and environ (KEY=VALUE list,
// scanned to discover DB_<n>_* connections).
func Load(env func(string) string, environ []string) (Config, error) {
	var c Config
	req := func(k string) (string, error) {
		v := env(k)
		if v == "" {
			return "", fmt.Errorf("%s is required", k)
		}
		return v, nil
	}
	var err error
	if c.CentralURL, err = req("CENTRAL_URL"); err != nil {
		return c, err
	}
	if c.Token, err = req("AGENT_TOKEN"); err != nil {
		return c, err
	}
	if c.S3.Bucket, err = req("S3_BUCKET"); err != nil {
		return c, err
	}
	if c.S3.Region, err = req("S3_REGION"); err != nil {
		return c, err
	}
	if c.S3.AccessKey, err = req("AWS_ACCESS_KEY_ID"); err != nil {
		return c, err
	}
	if c.S3.SecretKey, err = req("AWS_SECRET_ACCESS_KEY"); err != nil {
		return c, err
	}
	c.S3.Endpoint = env("S3_ENDPOINT")
	c.AllowInsecureCentral = env("ALLOW_INSECURE_CENTRAL") == "true"

	c.MaxConcurrent = 2
	if v := env("MAX_CONCURRENT_JOBS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("MAX_CONCURRENT_JOBS must be an integer >= 1, got %q", v)
		}
		c.MaxConcurrent = n
	}

	var idx []int
	for _, e := range environ {
		if m := nameRe.FindStringSubmatch(e); m != nil {
			n, _ := strconv.Atoi(m[1])
			idx = append(idx, n)
		}
	}
	sort.Ints(idx)
	seen := map[string]bool{}
	for _, n := range idx {
		p := fmt.Sprintf("DB_%d_", n)
		d := DBConn{Name: env(p + "NAME"), Host: env(p + "HOST"), User: env(p + "USER"), Password: env(p + "PASSWORD")}
		if d.Name == "" {
			return c, fmt.Errorf("%sNAME must not be empty", p)
		}
		if seen[d.Name] {
			return c, fmt.Errorf("duplicate connection name %q (%sNAME)", d.Name, p)
		}
		seen[d.Name] = true
		switch t := protocol.DBType(env(p + "TYPE")); t {
		case protocol.DBMySQL:
			d.Type, d.Port = t, 3306
		case protocol.DBPostgres:
			d.Type, d.Port = t, 5432
		default:
			return c, fmt.Errorf("%sTYPE must be mysql or postgres, got %q", p, string(t))
		}
		if d.Host == "" {
			return c, fmt.Errorf("%sHOST is required", p)
		}
		if d.User == "" {
			return c, fmt.Errorf("%sUSER is required", p)
		}
		if v := env(p + "PORT"); v != "" {
			port, err := strconv.Atoi(v)
			if err != nil || port < 1 || port > 65535 {
				return c, fmt.Errorf("%sPORT invalid: %q", p, v)
			}
			d.Port = port
		}
		for _, s := range strings.Split(env(p+"DATABASES"), ",") {
			if s = strings.TrimSpace(s); s != "" {
				d.Databases = append(d.Databases, s)
			}
		}
		if len(d.Databases) == 0 {
			d.Databases = []string{"*"}
		}
		c.Conns = append(c.Conns, d)
	}
	return c, nil
}
