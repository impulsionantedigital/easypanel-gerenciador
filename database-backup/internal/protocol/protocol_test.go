package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestJobJSONRoundTrip(t *testing.T) {
	in := Job{ID: 7, Kind: "restore", Connection: "pg", Database: "my-app", S3Key: "a/b.sql.gz"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"s3_key":"a/b.sql.gz"`) {
		t.Fatalf("expected snake_case s3_key, got %s", b)
	}
	var out Job
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip mismatch: %+v vs %+v", in, out)
	}
}

func TestConnectionJSONFields(t *testing.T) {
	b, err := json.Marshal(Connection{Name: "pg", Type: "postgres", ServerVersion: "17.2", Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"server_version":"17.2"`) {
		t.Fatalf("expected server_version, got %s", b)
	}
}

func TestSha256JSONFields(t *testing.T) {
	b, err := json.Marshal(Job{ID: 1, Kind: JobRestore, Sha256: "ab12"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"sha256":"ab12"`) {
		t.Fatalf("job: expected sha256, got %s", b)
	}
	b, _ = json.Marshal(JobFinish{Status: StatusSuccess, Sha256: "cd34"})
	if !strings.Contains(string(b), `"sha256":"cd34"`) {
		t.Fatalf("finish: expected sha256, got %s", b)
	}
	b, _ = json.Marshal(JobFinish{Status: StatusFailed})
	if strings.Contains(string(b), "sha256") {
		t.Fatalf("empty sha256 should be omitted, got %s", b)
	}
}
