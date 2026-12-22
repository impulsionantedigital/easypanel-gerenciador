package config

import (
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

func base() []string {
	return []string{
		"CENTRAL_URL=http://c", "AGENT_TOKEN=tok",
		"S3_BUCKET=b", "S3_REGION=r", "AWS_ACCESS_KEY_ID=k", "AWS_SECRET_ACCESS_KEY=s",
	}
}

func load(t *testing.T, extra ...string) (Config, error) {
	t.Helper()
	environ := append(base(), extra...)
	m := map[string]string{}
	for _, e := range environ {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return Load(func(k string) string { return m[k] }, environ)
}

func TestLoadDefaultsAndOrdering(t *testing.T) {
	c, err := load(t,
		"DB_3_NAME=b", "DB_3_TYPE=postgres", "DB_3_HOST=h3", "DB_3_USER=u",
		"DB_1_NAME=a", "DB_1_TYPE=mysql", "DB_1_HOST=h1", "DB_1_USER=u", "DB_1_DATABASES=app, crm",
	)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxConcurrent != 2 || c.CentralURL != "http://c" || c.Token != "tok" || c.S3.Bucket != "b" {
		t.Fatalf("%+v", c)
	}
	if len(c.Conns) != 2 || c.Conns[0].Name != "a" || c.Conns[1].Name != "b" {
		t.Fatalf("%+v", c.Conns)
	}
	if c.Conns[0].Type != protocol.DBMySQL || c.Conns[0].Port != 3306 || c.Conns[1].Port != 5432 {
		t.Fatalf("%+v", c.Conns)
	}
	if got := strings.Join(c.Conns[0].Databases, "|"); got != "app|crm" {
		t.Fatal(got)
	}
	if got := c.Conns[1].Databases; len(got) != 1 || got[0] != "*" {
		t.Fatal(got)
	}
}

func TestLoadErrors(t *testing.T) {
	ok := []string{"DB_1_NAME=a", "DB_1_TYPE=mysql", "DB_1_HOST=h", "DB_1_USER=u"}
	rep := func(k, v string) []string {
		var out []string
		for _, e := range ok {
			if !strings.HasPrefix(e, k+"=") {
				out = append(out, e)
			}
		}
		if v != "" {
			out = append(out, k+"="+v)
		}
		return out
	}
	cases := map[string]struct {
		extra []string
		want  string
	}{
		"type":    {rep("DB_1_TYPE", "mongo"), "DB_1_TYPE"},
		"host":    {rep("DB_1_HOST", ""), "DB_1_HOST"},
		"user":    {rep("DB_1_USER", ""), "DB_1_USER"},
		"port":    {append(append([]string{}, ok...), "DB_1_PORT=x"), "DB_1_PORT"},
		"maxconc": {append(ok, "MAX_CONCURRENT_JOBS=0"), "MAX_CONCURRENT_JOBS"},
		"dup":     {append(ok, "DB_2_NAME=a", "DB_2_TYPE=mysql", "DB_2_HOST=h", "DB_2_USER=u"), "duplicate"},
	}
	for n, tc := range cases {
		if _, err := load(t, tc.extra...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v", n, err)
		}
	}
	for _, miss := range []string{"CENTRAL_URL", "AGENT_TOKEN", "S3_BUCKET", "AWS_SECRET_ACCESS_KEY"} {
		var environ []string
		for _, e := range base() {
			if !strings.HasPrefix(e, miss+"=") {
				environ = append(environ, e)
			}
		}
		_, err := Load(func(k string) string {
			for _, e := range environ {
				if kk, v, _ := strings.Cut(e, "="); kk == k {
					return v
				}
			}
			return ""
		}, environ)
		if err == nil || !strings.Contains(err.Error(), miss) {
			t.Errorf("%s: err=%v", miss, err)
		}
	}
}

func TestAllowInsecureCentral(t *testing.T) {
	c, err := load(t)
	if err != nil || c.AllowInsecureCentral {
		t.Fatalf("default must be false: %v %v", c.AllowInsecureCentral, err)
	}
	c, err = load(t, "ALLOW_INSECURE_CENTRAL=true")
	if err != nil || !c.AllowInsecureCentral {
		t.Fatalf("want true: %v %v", c.AllowInsecureCentral, err)
	}
}
