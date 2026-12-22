// Package protocol defines the wire types exchanged between agents and the central server.
package protocol

type DBType string

const (
	DBMySQL    DBType = "mysql"
	DBPostgres DBType = "postgres"
)

type Connection struct {
	Name          string   `json:"name"`
	Type          DBType   `json:"type"`
	ServerVersion string   `json:"server_version"`
	Databases     []string `json:"databases"`
	Error         string   `json:"error,omitempty"`
}

type Heartbeat struct {
	AgentVersion string       `json:"agent_version"`
	Connections  []Connection `json:"connections"`
}

type JobKind string

const (
	JobBackup  JobKind = "backup"
	JobRestore JobKind = "restore"
)

type Job struct {
	ID         int64   `json:"id"`
	Kind       JobKind `json:"kind"`
	Connection string  `json:"connection"`
	Database   string  `json:"database"` // target database the agent acts on
	S3Key      string  `json:"s3_key"`   // backup: destination; restore: source
	// Meta: backup metadata (without db-version; the agent adds it).
	Meta map[string]string `json:"meta,omitempty"`
	// Sha256 (restore): expected lowercase hex SHA-256 of the stored gzip bytes.
	Sha256 string `json:"sha256,omitempty"`
}

const (
	StatusSuccess = "success"
	StatusFailed  = "failed"
)

type JobFinish struct {
	Status    string `json:"status"` // success|failed
	SizeBytes int64  `json:"size_bytes"`
	Error     string `json:"error,omitempty"`
	// Sha256 (backup): lowercase hex SHA-256 of the gzip bytes stored in S3.
	Sha256 string `json:"sha256,omitempty"`
}

type LogChunk struct {
	Text string `json:"text"`
}
