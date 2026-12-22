//go:build integration

package testenv

import (
	"net"
	"testing"
	"time"
)

func TestServicesReachable(t *testing.T) {
	for name, addr := range map[string]string{
		"minio": MinIOEndpoint(), "pg14": PG14(), "pg17": PG17(), "pg18": PG18(), "mysql8": MySQL8(), "mariadb": MariaDB(),
	} {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Errorf("%s (%s): %v", name, addr, err)
			continue
		}
		c.Close()
	}
}
