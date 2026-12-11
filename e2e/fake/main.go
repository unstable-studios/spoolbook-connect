// A stand-in for spoolbook's token API: logs each request. Who the token is
// and the library's spools answer fixed bodies; a spool write answers 200.
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// library has the two spools the drive links.
const library = `{"revision":1,"filaments":[{"id":"prusament/pla-test","brand":"Prusament","name":"PLA","material":"PLA",
"colors":[{"id":"galaxy-black","name":"Galaxy Black","swatch":["#3D3E3D"],"sizes":[]}],
"spools":[{"id":"s1","color":"galaxy-black","remaining":800},{"id":"s2","color":"galaxy-black","remaining":432}]}],"moved":[]}`

func main() {
	f, _ := os.OpenFile(os.Args[1], os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		auth := r.Header.Get("Authorization")
		fmt.Fprintf(f, "%s %s auth_ok=%v %s\n", r.Method, r.URL.Path, len(auth) > 20, b)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/token"):
			_, _ = w.Write([]byte(`{"library":{"id":"lib_e2e0123456789ab","name":"e2e"},"token":{"id":"0123456789abcdef","name":"Connect"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/spools"):
			_, _ = w.Write([]byte(library))
		default:
			_, _ = w.Write([]byte(`{"spool":{},"revision":1,"changed":true}`))
		}
	})
	_ = http.ListenAndServe("127.0.0.1:8787", nil)
}
