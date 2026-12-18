package main

import (
	"strconv"
	"strings"
	"testing"
)

// TestControllerManagerArgs guards the client rate limit of the
// controller-manager: with per-controller ServiceAccounts its start needs
// ~180 requests, and a lower burst costs seconds of the boot
// (docs/boot-time.md).
func TestControllerManagerArgs(t *testing.T) {
	flags := map[string]string{}
	for _, a := range controllerManagerArgs() {
		k, v, _ := strings.Cut(a, "=")
		flags[k] = v
	}
	if flags["--use-service-account-credentials"] != "true" {
		t.Errorf("--use-service-account-credentials = %q, want true", flags["--use-service-account-credentials"])
	}
	for flag, min := range map[string]int{"--kube-api-qps": 50, "--kube-api-burst": 200} {
		n, err := strconv.Atoi(flags[flag])
		if err != nil || n < min {
			t.Errorf("%s = %q, want a number >= %d", flag, flags[flag], min)
		}
	}
}
