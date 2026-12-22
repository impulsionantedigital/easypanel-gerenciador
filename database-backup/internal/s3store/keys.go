package s3store

import (
	"strings"
	"time"
)

const defaultFolderTpl = "{servidor}/{conexao}"

// BuildBackupKey builds {folder}/{db}/{YYYY-MM-DD_HH-mm-ss}.sql.gz. The timestamp is
// formatted from t as given (callers convert to the configured timezone).
func BuildBackupKey(folderTpl, server, conn, db string, t time.Time) string {
	if strings.Trim(folderTpl, "/ ") == "" {
		folderTpl = defaultFolderTpl
	}
	folder := strings.NewReplacer("{servidor}", server, "{conexao}", conn, "{banco}", db).Replace(folderTpl)
	var parts []string
	for _, p := range strings.Split(folder, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	parts = append(parts, db, t.Format("2006-01-02_15-04-05")+".sql.gz")
	return strings.Join(parts, "/")
}

// SelfBackupKey is the key of the central's SQLite self-backup for day t.
func SelfBackupKey(t time.Time) string {
	return "_central/" + t.Format("2006-01-02") + ".db.gz"
}
