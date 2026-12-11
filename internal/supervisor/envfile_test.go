package supervisor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnvFileReadsExportsAndQuotes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "env")
	_ = os.WriteFile(p, []byte("# comment\nexport URL='https://x/hook'\nSECRET=\"abc\"\n"), 0o600)
	v := envFile(p)
	if v["URL"] != "https://x/hook" || v["SECRET"] != "abc" {
		t.Fatalf("%v", v)
	}
}
