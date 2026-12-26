package lab

import (
	"os"
	"strings"
	"testing"
)

// The dind script adds an open tcp://0.0.0.0:2375 when its first argument is a flag.
func TestDocker_EntrypointOpensNoTCPPort(t *testing.T) {
	b, err := os.ReadFile("../../deploy/entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\ndockerd-entrypoint.sh dockerd ") {
		t.Fatal("deploy/entrypoint.sh must pass dockerd as the first argument to dockerd-entrypoint.sh")
	}
}
