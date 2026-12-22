package dbclient

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

func TestCheckName(t *testing.T) {
	for _, bad := range []string{"", "-x", "--help", "a\nb", "a\tb", "a\x00b", "a\rb", "a\x7fb"} {
		if checkName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"my-app", "Loja", "a b", "ação", "a'b", "a`b", `a"b`} {
		if err := checkName(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
}

func TestDecodeNames(t *testing.T) {
	// "b\nmysql", "a", "mysql", "sys"
	in := "62" + "0a" + "6d7973716c\n61\n6d7973716c\n737973\n\n"
	got, err := decodeNames(in, "mysql", "sys")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b\nmysql"}; !slices.Equal(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
	if _, err := decodeNames("zz"); err == nil {
		t.Error("bad hex accepted")
	}
}

func TestBothClientsRejectControlNames(t *testing.T) {
	for _, typ := range []protocol.DBType{protocol.DBMySQL, protocol.DBPostgres} {
		cl, err := New(config.DBConn{Type: typ, Host: "h", Port: 1, User: "u"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, name := context.Background(), "a\nb"
		var b bytes.Buffer
		for op, err := range map[string]error{
			"dump":     cl.Dump(ctx, name, &b, &b),
			"recreate": cl.Recreate(ctx, name),
			"restore":  cl.Restore(ctx, name, strings.NewReader(""), io.Discard),
		} {
			if err == nil || !strings.Contains(err.Error(), "control characters") {
				t.Errorf("%s %s: %v", typ, op, err)
			}
		}
	}
}
