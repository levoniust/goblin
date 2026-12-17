package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
)

// bridge HOST SERVER MODEL PORT: one model server of one computer on 127.0.0.1:PORT, for the model tests. Unlike the
// gateway it never gives a request to another computer or model: a test must not score the wrong one. What goes wrong
// there (asleep, switched off, crashed) comes back as an error.
func bridge(host, server, model string, port int) {
	h := findHost(host)
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		die("%v", err)
	}
	fmt.Fprintf(os.Stderr, "%s on %s (%s) on http://%s/v1\n", model, h.Name, server, ln.Addr())
	http.Serve(ln, bridgeHandler(h, server, model))
}

func bridgeHandler(h *hostRef, server, model string) http.Handler {
	mx := http.NewServeMux()
	mx.HandleFunc("POST /v1/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&req) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		req["model"] = model
		body, _ := json.Marshal(req)
		to := *h // a computer that was away may come back at another address
		resp, err := rawCall(r.Context(), &to, "POST", "/api/llm/"+url.PathEscape(server)+"/v1/"+r.PathValue("rest"), body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if v := resp.Header.Get("Content-Type"); v != "" {
			w.Header().Set("Content-Type", v)
		}
		w.WriteHeader(resp.StatusCode)
		f, _ := w.(http.Flusher)
		buf := make([]byte, 16<<10)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				w.Write(buf[:n])
				if f != nil {
					f.Flush()
				}
			}
			if err == io.EOF {
				return
			}
			if err != nil {
				panic(http.ErrAbortHandler) // broken off there: broken off here too, not a normal end
			}
		}
	})
	return mx
}
