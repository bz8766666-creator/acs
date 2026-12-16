package strixrunner

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// StartDockerAuthProxy runs a loopback-only reverse proxy that injects the
// dedicated Strix Docker proxy token. Strix's docker-py client has no custom
// header option; the child gets DOCKER_HOST=tcp://127.0.0.1:2376 and never sees
// the token in its environment or arguments. The upstream remains the
// least-privilege docker-socket-proxy-strix service.
func (s *Server) StartDockerAuthProxy(ctx context.Context) error {
	if strings.TrimSpace(s.cfg.DockerHost) == "" || strings.TrimSpace(s.cfg.DockerToken) == "" {
		return nil
	}
	target, err := url.Parse(s.cfg.DockerHost)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return errors.New("strix docker auth proxy: invalid STRIX_DOCKER_HOST")
	}
	addr := s.cfg.DockerLocalAddr
	if addr == "" {
		addr = "127.0.0.1:2376"
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	director := rp.Director
	rp.Director = func(req *http.Request) {
		director(req)
		req.Header.Set("X-Strix-Docker-Token", s.cfg.DockerToken)
	}
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, "strix docker proxy unavailable: "+err.Error(), http.StatusBadGateway)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: rp, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	go func() {
		log.Printf("[strix-runner] local docker auth proxy listening on %s -> %s", addr, target.Host)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[strix-runner] local docker auth proxy error: %v", err)
		}
	}()
	return nil
}

func (s *Server) childDockerHost() string {
	if strings.TrimSpace(s.cfg.DockerHost) == "" || strings.TrimSpace(s.cfg.DockerToken) == "" {
		return ""
	}
	addr := s.cfg.DockerLocalAddr
	if addr == "" {
		addr = "127.0.0.1:2376"
	}
	return "tcp://" + addr
}
