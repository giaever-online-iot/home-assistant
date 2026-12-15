package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T5 (W-15 D2b, D7): snapConfigJSON reads the ha-api namespace, so validate
// sees ha-api.port and can refuse ha-api.token.
func TestSnapConfigJSONReadsHAAPI(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"[ \"$3\" = ha-api ] && echo '{\"ha-api\":{\"port\":8124}}' && exit 0\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "snapctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	data, err := snapConfigJSON()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"ha-api":{"port":8124}}` {
		t.Errorf("snapConfigJSON = %s", data)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "get -d ha-api\n") {
		t.Errorf("snapctl calls %q lack get -d ha-api", calls)
	}
}
