// Synthetic local test fixture; never a production service.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
)

func main() {
	addr := os.Getenv("MOCK_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18081"
	}
	rows := map[string]struct {
		Unit  string
		Value float64
	}{
		"GridActivePower": {"W", -320}, "GridBuyActiveEnergy": {"Wh", 123456}, "ProductionActivePower": {"W", 0}, "ProductionActiveEnergy": {"Wh", 456789}, "EssDischargePower": {"W", 275}, "EssSoc": {"%", 77},
	}
	http.HandleFunc("/rest/channel/_sum/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != "x" || p != "lab-read-password" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/rest/channel/_sum/")
		row, ok := rows[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"address": "_sum/" + name, "type": "INTEGER", "accessMode": "RO", "unit": row.Unit, "value": row.Value})
	})
	log.Fatal(http.ListenAndServe(addr, nil))
}
