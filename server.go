package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"
)

//go:embed web
var webFS embed.FS

func newKey() string {
	b := make([]byte, 18)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (e *engine) handler(key string) http.Handler {
	web, _ := fs.Sub(webFS, "web")
	files := http.FileServerFS(web)
	mux := http.NewServeMux()
	open := func(r *http.Request) bool {
		c, err := r.Cookie("stackmove")
		return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(key)) == 1
	}
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if k := r.URL.Query().Get("key"); k != "" {
			if subtle.ConstantTimeCompare([]byte(k), []byte(key)) == 1 {
				http.SetCookie(w, &http.Cookie{Name: "stackmove", Value: key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(e.view())
	})
	post := func(name string, f func(r *http.Request) error) {
		mux.HandleFunc("POST /api/"+name, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			w.Header().Set("Content-Type", "application/json")
			if err := f(r); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			w.Write(e.view())
		})
	}
	post("scan", func(*http.Request) error { return e.Scan() })
	post("connect", func(r *http.Request) error {
		var b struct {
			Host string
			Port int
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Connect(b.Host, b.Port)
	})
	post("plan", func(r *http.Request) error {
		var b struct {
			Picked, Skip map[string]bool
			Map          map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Plan(b.Picked, b.Map, b.Skip)
	})
	post("goto", func(r *http.Request) error {
		var b struct{ Phase string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Goto(b.Phase)
	})
	post("copy", func(*http.Request) error { return e.Copy() })
	post("switch", func(*http.Request) error { return e.Switch() })
	post("cancel", func(*http.Request) error { e.Cancel(); return nil })
	post("retry", func(r *http.Request) error {
		var b struct{ Stack string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Retry(b.Stack)
	})
	post("rollback", func(r *http.Request) error {
		var b struct{ Force bool }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Rollback(b.Force)
	})
	post("finish", func(*http.Request) error { return e.Finish() })
	post("home", func(*http.Request) error { return e.Home() })
	post("begin", func(r *http.Request) error {
		var b struct{ Task string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Begin(b.Task)
	})
	post("pack", func(r *http.Request) error {
		var b PackOptions
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Pack(b)
	})
	post("open", func(r *http.Request) error {
		var b struct{ File, Password string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Open(b.File, b.Password)
	})
	post("unpack", func(*http.Request) error { return e.Unpack() })
	post("resume", func(*http.Request) error { return e.Resume() })
	post("shift", func(r *http.Request) error {
		var b struct{ Path, Dest string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Shift(b.Path, b.Dest)
	})
	post("unshift", func(*http.Request) error { return e.Unshift() })
	post("tidy", func(r *http.Request) error {
		var b struct{ Delete bool }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Tidy(b.Delete)
	})
	post("send", func(r *http.Request) error {
		var b struct{ Items []string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Send(b.Items)
	})
	post("save", func(r *http.Request) error {
		var b struct{ Stack string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.SaveSettings(b.Stack)
	})
	post("clear", func(r *http.Request) error {
		var b struct{ Items []string }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			return err
		}
		return e.Clear(b.Items)
	})
	mux.HandleFunc("GET /api/file", e.download)
	mux.HandleFunc("POST /api/upload", e.upload)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if len(r.URL.Path) > 4 && r.URL.Path[:5] == "/api/" {
			// The custom header stops other websites from sending requests here.
			if !open(r) || r.Method == http.MethodPost && r.Header.Get("X-Stackmove") == "" {
				http.Error(w, `{"error":"Open the link stackmove printed in your terminal."}`, http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func newServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
}
