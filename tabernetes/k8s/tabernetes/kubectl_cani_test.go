package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// kubectl auth can-i answers "no" with os.Exit(1) upstream, which ended the
// tab (#128). In-process it must return exit code 1 instead.
func TestKubectlAuthCanI(t *testing.T) {
	var allowed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview",
			"status": map[string]any{"allowed": allowed},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "`+srv.URL+`"}}]
users: [{name: u, user: {}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
`), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		allowed bool
		args    []string
		out     string
		code    int
	}{
		{false, nil, "no\n", 1},
		{true, nil, "yes\n", 0},
		{false, []string{"--quiet"}, "", 1},
		{true, []string{"-q"}, "", 0},
	} {
		allowed = tc.allowed
		args := append([]string{"--kubeconfig", kubeconfig, "auth", "can-i", "get", "/healthz"}, tc.args...)
		var out, errOut bytes.Buffer
		// Before the fix, os.Exit(1) ended the test binary here.
		code := runKubectl(context.Background(), args, nil, &out, &errOut)
		if code != tc.code || out.String() != tc.out || errOut.Len() != 0 {
			t.Errorf("allowed=%v %v: code %d, stdout %q, stderr %q; want %d, %q, no stderr",
				tc.allowed, tc.args, code, out.String(), errOut.String(), tc.code, tc.out)
		}
	}
}
