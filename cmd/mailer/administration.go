package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

func adminSettings() (cipher.AEAD, bool, bool, error) {
	swagger, err := strconv.ParseBool(env("SWAGGER_ENABLED", "false"))
	if err != nil {
		return nil, false, false, errors.New("SWAGGER_ENABLED должен быть true или false")
	}
	metrics, err := strconv.ParseBool(env("METRICS_ENABLED", "true"))
	if err != nil {
		return nil, false, false, errors.New("METRICS_ENABLED должен быть true или false")
	}
	raw := os.Getenv("ADMIN_SETTINGS_KEY")
	if raw == "" {
		return nil, swagger, metrics, nil
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, false, false, errors.New("ADMIN_SETTINGS_KEY должен содержать 32 байта в Base64")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, false, err
	}
	settings, err := cipher.NewGCM(block)
	return settings, swagger, metrics, err
}

func startMetrics(handler http.Handler) (*http.Server, error) {
	addr := env("METRICS_ADDR", ":9090")
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	token := os.Getenv("METRICS_TOKEN")
	expected := sha256.Sum256([]byte("Bearer " + token))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		provided := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if token != "" && subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="multisender-metrics"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 6 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics listener", "error", err)
		}
	}()
	return server, nil
}
