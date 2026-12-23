package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/lieyanc/FireGateway/internal/gost"
)

func (s *Server) requireGost(w http.ResponseWriter) bool {
	if s.Gost == nil {
		fail(w, http.StatusNotImplemented, "not_supported", "GOST ingress manager is not available")
		return false
	}
	return true
}

func (s *Server) gostStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.Gost.Status(r.Context()))
}

func (s *Server) gostGetConfig(w http.ResponseWriter, _ *http.Request) {
	if !s.requireGost(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":   s.Gost.Config(),
		"detected": s.Gost.DetectNetworkHints(),
	})
}

func (s *Server) gostPutConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var patch gost.ConfigPatch
	if !decode(w, r, &patch, 64<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cfg, err := s.Gost.UpdateConfig(ctx, patch)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config": cfg,
		"status": s.Gost.Status(r.Context()),
	})
}

func (s *Server) gostServiceAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var err error
	switch r.PathValue("action") {
	case "start":
		err = s.Gost.StartService(ctx)
	case "stop":
		err = s.Gost.StopService()
	case "restart":
		err = s.Gost.RestartService(ctx)
	case "reload":
		err = s.Gost.Reload(ctx)
	default:
		fail(w, http.StatusBadRequest, "bad_request", "action must be start, stop, restart, or reload")
		return
	}
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Gost.Status(r.Context()))
}

func (s *Server) gostInstallBinary(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	info, err := s.Gost.InstallBinary(ctx)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"binary": info,
		"status": s.Gost.Status(r.Context()),
	})
}

func (s *Server) gostGenerateCert(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var opts gost.SelfSignedOptions
	if err := decodeOptional(w, r, &opts, 16<<10); err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	info, err := s.Gost.GenerateSelfSigned(ctx, opts)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"certificate": info,
		"status":      s.Gost.Status(r.Context()),
	})
}

func (s *Server) gostImportCert(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var body struct {
		CertPEM string `json:"certPem"`
		KeyPEM  string `json:"keyPem"`
	}
	if !decode(w, r, &body, 256<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	info, err := s.Gost.ImportCertificate(ctx, body.CertPEM, body.KeyPEM)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"certificate": info,
		"status":      s.Gost.Status(r.Context()),
	})
}

func (s *Server) gostListCredentials(w http.ResponseWriter, _ *http.Request) {
	if !s.requireGost(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": s.Gost.ListCredentials(),
	})
}

func (s *Server) gostCreateCredential(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var in gost.CredentialInput
	if err := decodeOptional(w, r, &in, 16<<10); err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cred, err := s.Gost.CreateCredential(ctx, in)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"item":     cred.View(),
		"password": cred.Password,
	})
}

func (s *Server) gostUpdateCredential(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var patch gost.CredentialPatch
	if !decode(w, r, &patch, 16<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	item, err := s.Gost.UpdateCredential(ctx, r.PathValue("id"), patch)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) gostRotateCredential(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var body struct {
		Password string `json:"password,omitempty"`
	}
	if err := decodeOptional(w, r, &body, 8<<10); err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cred, err := s.Gost.RotateCredential(ctx, r.PathValue("id"), body.Password)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":     cred.View(),
		"password": cred.Password,
	})
}

func (s *Server) gostDeleteCredential(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.Gost.DeleteCredential(ctx, r.PathValue("id")); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) gostExportCredential(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	var opts gost.ExportOptions
	if err := decodeOptional(w, r, &opts, 16<<10); err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error())
		return
	}
	exp, err := s.Gost.ExportCredential(r.PathValue("id"), opts)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, exp)
}

func (s *Server) gostLogs(w http.ResponseWriter, r *http.Request) {
	if !s.requireGost(w) {
		return
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 {
		limit = 200
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": s.Gost.Logs(min(limit, 1000)),
	})
}

func decodeOptional(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
