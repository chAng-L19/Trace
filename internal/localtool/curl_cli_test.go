package localtool

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHTTPClientCommands(t *testing.T) {
	for _, name := range []string{"curl", "curl-cffi"} {
		t.Run(name, func(t *testing.T) {
			bin, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("%s not installed", name)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = w.Write([]byte("fixture " + r.Method))
			}))
			defer server.Close()
			args := []string{"-q", "-sS", server.URL}
			if name == "curl-cffi" {
				args = []string{"get", server.URL, "--body"}
			}
			out, err := exec.Command(bin, args...).CombinedOutput()
			if err != nil || !strings.Contains(string(out), "fixture GET") || calls.Load() != 1 {
				t.Fatalf("GET: %q %v, calls=%d", out, err, calls.Load())
			}
			if name == "curl-cffi" {
				if err := exec.Command(bin, "-s", server.URL).Run(); err == nil || calls.Load() != 1 {
					t.Fatalf("invalid argv reached a client: %v, calls=%d", err, calls.Load())
				}
			}
		})
	}
}
