package app

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
)


// RPCHandler exposes App over HTTP for browser mode: POST /rpc/<Method> with
// a JSON array of arguments and the session token in X-DBX-Token.
func RPCHandler(a *App, assets fs.FS, token string) http.Handler {
	files := http.FileServer(http.FS(assets))
	av := reflect.ValueOf(a)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !strings.HasPrefix(r.URL.Path, "/rpc/") {
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DBX-Token")), []byte(token)) != 1 {
			http.Error(w, "token", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "origin", http.StatusForbidden)
				return
			}
		}
		name := strings.TrimPrefix(r.URL.Path, "/rpc/")
		m := av.MethodByName(name)
		if !m.IsValid() {
			writeRPC(w, nil, fmt.Errorf("ไม่มีเมธอด %s", name))
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 256<<20))
		var raw []json.RawMessage
		if len(body) > 0 {
			if err := json.Unmarshal(body, &raw); err != nil {
				writeRPC(w, nil, err)
				return
			}
		}
		mt := m.Type()
		if len(raw) != mt.NumIn() {
			writeRPC(w, nil, fmt.Errorf("%s ต้องการ %d อาร์กิวเมนต์", name, mt.NumIn()))
			return
		}
		args := make([]reflect.Value, mt.NumIn())
		for i := range args {
			p := reflect.New(mt.In(i))
			if err := json.Unmarshal(raw[i], p.Interface()); err != nil {
				writeRPC(w, nil, fmt.Errorf("อาร์กิวเมนต์ที่ %d: %w", i+1, err))
				return
			}
			args[i] = p.Elem()
		}
		out := m.Call(args)
		var result any
		var err error
		for _, v := range out {
			if v.Type().Implements(reflect.TypeOf((*error)(nil)).Elem()) {
				if !v.IsNil() {
					err = v.Interface().(error)
				}
				continue
			}
			result = v.Interface()
		}
		writeRPC(w, result, err)
	})
}

func writeRPC(w http.ResponseWriter, result any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"result": result})
}

// NewToken makes the random token that guards the RPC endpoint.
func NewToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Listen opens a loopback port (0 = any free one).
func Listen(port int) (net.Listener, error) {
	return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
}
