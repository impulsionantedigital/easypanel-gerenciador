package s3store

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

const defaultFolderTpl = "{servidor}/{conexao}"

// reservedPrefix is the namespace of the central's self-backups.
const reservedPrefix = "_central"

// sanitizeSegment makes v safe as a single key path segment.
func sanitizeSegment(v string) string {
	v = strings.NewReplacer("/", "_", "\\", "_").Replace(v)
	if v == "" || v == "." || v == ".." {
		return "_"
	}
	return v
}

// BuildBackupKey builds {folder}/{db}/{YYYY-MM-DD_HH-mm-ss}-{6 hex}.sql.gz. The
// timestamp is formatted from t as given (callers convert to the configured
// timezone); the random suffix avoids collisions within the same second.
func BuildBackupKey(folderTpl, server, conn, db string, t time.Time) string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("s3store: crypto/rand: " + err.Error())
	}
	return BuildBackupKeyWithSuffix(folderTpl, server, conn, db, t, hex.EncodeToString(b[:]))
}

// BuildBackupKeyWithSuffix is BuildBackupKey with an explicit suffix (for tests).
func BuildBackupKeyWithSuffix(folderTpl, server, conn, db string, t time.Time, suffix string) string {
	if strings.Trim(folderTpl, "/ ") == "" {
		folderTpl = defaultFolderTpl
	}
	folder := strings.NewReplacer("{servidor}", sanitizeSegment(server), "{conexao}", sanitizeSegment(conn),
		"{banco}", sanitizeSegment(db)).Replace(folderTpl)
	var parts []string
	for _, p := range strings.Split(folder, "/") {
		if p != "" {
			parts = append(parts, sanitizeSegment(p))
		}
	}
	parts = append(parts, sanitizeSegment(db), t.Format("2006-01-02_15-04-05")+"-"+suffix+".sql.gz")
	if parts[0] == reservedPrefix {
		parts[0] = "_" + parts[0]
	}
	return strings.Join(parts, "/")
}

// SelfBackupKey is the key of the central's SQLite self-backup for day t.
func SelfBackupKey(t time.Time) string {
	return reservedPrefix + "/" + t.Format("2006-01-02") + ".db.gz"
}
