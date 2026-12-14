package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"oretrace/internal/library"
)

func TestLibraryIO(t *testing.T) {
	const secret = "11111111-1111-4111-8111-111111111111"
	dir := t.TempDir()
	var out, diag bytes.Buffer
	src := strings.NewReader("vless://" + secret + "@node.example:443#Germany")
	if err := ImportProfiles(t.Context(), "", dir, []string{"--name", "test"}, src, &out, &diag); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Imported 1 profile(s) into test\n" || diag.Len() != 0 {
		t.Fatal("unexpected output")
	}
	ps, err := library.LoadProfiles(dir)
	if err != nil || len(ps) != 1 {
		t.Fatal(err)
	}
	out.Reset()
	if err := ListProfiles(ps, []string{"--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var result []map[string]string
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result) != 1 || len(result[0]) != 7 || result[0]["id"] != ps[0].ID || strings.Contains(out.String(), secret) {
		t.Fatal("invalid or unsafe JSON")
	}
	out.Reset()
	if err := ListSubscriptions(dir, []string{"--json"}, &out); err != nil || !json.Valid(out.Bytes()) {
		t.Fatal("invalid subscription JSON", err)
	}
	out.Reset()
	if err := ImportProfiles(t.Context(), "", dir, []string{"https://example.invalid/" + secret}, nil, &out, &diag); err == nil || out.Len() != 0 || diag.Len() != 0 || strings.Contains(err.Error(), secret) {
		t.Fatal("positional URL echoed or accepted")
	}
}
