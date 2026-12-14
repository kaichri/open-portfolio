package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
)

func (s *Server) handleGetMigrationPlan(w http.ResponseWriter, r *http.Request) {
	plan, err := s.imports.GetMigrationPlan(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleUpsertCutoverPolicy(w http.ResponseWriter, r *http.Request) {
	var in imports.UpsertCutoverPolicyInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	p, err := s.imports.UpsertCutoverPolicy(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleCoinbaseStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.coinbase.GetStatus(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleCoinbaseSync(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode string `json:"mode"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil {
			writeDomainError(w, r, err)
			return
		}
	}
	res, err := s.coinbase.Sync(r.Context(), in.Mode)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCoinbaseReconcile(w http.ResponseWriter, r *http.Request) {
	rows, err := s.coinbase.ReconcileBalances(r.Context(), "")
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rows})
}

func (s *Server) handleCoinbaseCSVImport(w http.ResponseWriter, r *http.Request) {
	const maxCSVBytes = 10 << 20
	const maxRequestBytes = maxCSVBytes + (128 << 10) // 10 MiB file + multipart overhead

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)

	var filename string
	var csvBytes []byte

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV multipart upload exceeds 10 MiB limit"))
				return
			}
			writeDomainError(w, r, domain.ValidationError("INVALID_MULTIPART", "could not parse multipart form"))
			return
		}
		defer r.MultipartForm.RemoveAll()

		var file io.ReadCloser
		var err error
		if r.MultipartForm != nil {
			for _, fhs := range r.MultipartForm.File {
				if len(fhs) > 0 {
					if fhs[0].Size > maxCSVBytes {
						writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV file exceeds 10 MiB limit"))
						return
					}
					filename = fhs[0].Filename
					file, err = fhs[0].Open()
					break
				}
			}
		}
		if err != nil || file == nil {
			writeDomainError(w, r, domain.ValidationError("MISSING_CSV_FILE", "multipart CSV file is required"))
			return
		}
		defer file.Close()
		csvBytes, err = io.ReadAll(io.LimitReader(file, maxCSVBytes+1))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV file exceeds 10 MiB limit"))
				return
			}
			writeDomainError(w, r, domain.ValidationError("CSV_READ_FAILED", "failed to read CSV upload"))
			return
		}
		if len(csvBytes) > maxCSVBytes {
			writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV file exceeds 10 MiB limit"))
			return
		}
	} else {
		filename = r.URL.Query().Get("filename")
		if filename == "" {
			filename = "coinbase-fallback.csv"
		}
		var err error
		csvBytes, err = io.ReadAll(io.LimitReader(r.Body, maxCSVBytes+1))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV payload exceeds 10 MiB limit"))
				return
			}
			writeDomainError(w, r, domain.ValidationError("CSV_READ_FAILED", "failed to read CSV payload"))
			return
		}
		if len(csvBytes) > maxCSVBytes {
			writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "CSV payload exceeds 10 MiB limit"))
			return
		}
	}

	if len(csvBytes) == 0 {
		writeDomainError(w, r, domain.ValidationError("EMPTY_CSV", "CSV payload is empty"))
		return
	}
	res, err := s.coinbase.ImportCSVFallback(r.Context(), filename, csvBytes)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
