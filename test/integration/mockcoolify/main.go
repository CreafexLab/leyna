// Command mockcoolify emulates the two Coolify API endpoints Leyna uses and
// restarts a real container through the Docker Engine API. Test use only.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	mu   sync.Mutex
	deps = map[string]string{}
	n    int
)

func docker() *http.Client {
	return &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}}
}

func main() {
	token, app, uuid := os.Getenv("TOKEN"), os.Getenv("APP_CONTAINER"), os.Getenv("APP_UUID")
	http.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/applications/"+uuid+"/restart":
			mu.Lock()
			n++
			id := fmt.Sprintf("dep-%d", n)
			deps[id] = "queued"
			mu.Unlock()
			go func() {
				time.Sleep(500 * time.Millisecond)
				mu.Lock()
				deps[id] = "in_progress"
				mu.Unlock()
				resp, err := docker().Post("http://docker/containers/"+app+"/restart?t=3", "application/json", nil)
				st := "finished"
				if err != nil || resp.StatusCode/100 != 2 {
					st = "failed"
				}
				mu.Lock()
				deps[id] = st
				mu.Unlock()
				log.Printf("restart %s: %s", id, st)
			}()
			json.NewEncoder(w).Encode(map[string]string{"message": "Restart request queued.", "deployment_uuid": id})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/deployments/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/deployments/")
			mu.Lock()
			st, ok := deps[id]
			mu.Unlock()
			if !ok {
				w.WriteHeader(404)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"deployment_uuid": id, "status": st})
		case r.URL.Path == "/api/v1/count":
			mu.Lock()
			fmt.Fprint(w, n)
			mu.Unlock()
		default:
			w.WriteHeader(404)
		}
	})
	log.Fatal(http.ListenAndServe(":8080", nil))
}
