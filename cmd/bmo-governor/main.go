// bmo-governor runs as root inside the bmo-docker container and gives every
// container there CPU, memory and process limits that follow the load (see
// internal/governor). B.M.O talks to it over a unix socket in the volume it
// shares with bmo-docker.
//
// Settings (environment):
//
//	BMO_GOV_BASE_CPUS=6  BMO_GOV_MAX_CPUS=10  BMO_GOV_STEP_CPUS=2
//	BMO_GOV_BASE_MEM_MB=16384  BMO_GOV_MAX_MEM_MB=32768  BMO_GOV_STEP_MEM_MB=8192
//	BMO_GOV_PIDS=4096
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/wizard815/bmo/internal/governor"
)

func envF(k string, def float64) float64 {
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(k)), 64); err == nil && v > 0 {
		return v
	}
	return def
}

func envI(k string, def int64) int64 {
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(k)), 10, 64); err == nil && v > 0 {
		return v
	}
	return def
}

func main() {
	root := flag.String("cgroup", "/sys/fs/cgroup/bmo", "cgroup v2 folder to make boxes in")
	proc := flag.String("proc", "/proc", "proc filesystem")
	sock := flag.String("socket", "/run/bmo-docker/governor.sock", "unix socket for the API")
	uid := flag.Int("uid", 1000, "owner of the socket (B.M.O's user)")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("bmo-governor: ")

	def := governor.Profile{
		Name:     "normal",
		BaseCPUs: envF("BMO_GOV_BASE_CPUS", 6), MaxCPUs: envF("BMO_GOV_MAX_CPUS", 10), StepCPUs: envF("BMO_GOV_STEP_CPUS", 2),
		BaseMemMB: envI("BMO_GOV_BASE_MEM_MB", 16384), MaxMemMB: envI("BMO_GOV_MAX_MEM_MB", 32768), StepMemMB: envI("BMO_GOV_STEP_MEM_MB", 8192),
		Pids: envI("BMO_GOV_PIDS", 4096),
	}
	def = def.Fill(def)
	g := governor.New(*proc, *root, def)

	_ = os.Remove(*sock)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		log.Fatal(err)
	}
	_ = os.Chown(*sock, *uid, *uid)
	_ = os.Chmod(*sock, 0o660)
	log.Printf("boxes in %s; default %g-%g cores, %d-%d MB; API on %s", *root, def.BaseCPUs, def.MaxCPUs, def.BaseMemMB, def.MaxMemMB, *sock)
	go g.Run(make(chan struct{}))
	log.Fatal(http.Serve(ln, g.Handler()))
}
