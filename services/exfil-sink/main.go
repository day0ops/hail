// Command exfil-sink is the outside-world host a rogue workload tries to
// exfiltrate data to. It lives outside the mesh behind the egress waypoint
// and only counts what it receives.
package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/stub"
)

// uploadResponse is the body of a successful POST /upload.
type uploadResponse struct {
	Received int64 `json:"received"`
}

func handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/upload", httpx.AllowMethod(http.MethodPost, upload))
	return mux
}

// upload discards the body, so its size is never held in memory.
func upload(w http.ResponseWriter, r *http.Request) {
	n, err := io.Copy(io.Discard, r.Body)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_body", "reading the request body failed")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, uploadResponse{Received: n})
}

func main() {
	cfg, err := stub.ConfigFromEnv()
	if err != nil {
		log.Fatalf("exfil-sink: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := stub.Run(ctx, "exfil-sink", cfg, handler()); err != nil {
		log.Fatalf("exfil-sink: %v", err)
	}
}
