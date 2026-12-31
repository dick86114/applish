package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
)

func (h *Handler) handleAdminTokenRotate(w http.ResponseWriter, r *http.Request, product string) {
	res, err := h.svc.RotateToken(product)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleAdminRetentionGet(w http.ResponseWriter, r *http.Request, product string) {
	settings, err := h.svc.GetRetention(product)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handleAdminRetentionPut(w http.ResponseWriter, r *http.Request, product string) {
	if !h.requireJSONContentType(w, r) {
		return
	}
	data, ok := h.readJSONBody(w, r, maxProfileBodyBytes)
	if !ok {
		return
	}
	var in RetentionInput
	if err := json.Unmarshal(data, &in); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_retention", "keepVersions must be an integer, keepDays must be an integer and autoCleanup must be a boolean"))
			return
		}
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return
	}
	settings, err := h.svc.SaveRetention(product, in)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handleAdminStorageGet(w http.ResponseWriter, r *http.Request, product string) {
	usage, err := h.svc.StorageUsage(product)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

// readDryRunBody parses the optional cleanup/sweep dryRun flag. An empty body,
// an empty JSON object, or a missing/null dryRun field all default to
// dryRun=true (preview only); destructive execution requires an explicit
// {"dryRun":false}. A non-object JSON body or non-boolean dryRun value is
// rejected with 400.
func (h *Handler) readDryRunBody(w http.ResponseWriter, r *http.Request) (bool, bool) {
	if !h.requireJSONContentType(w, r) {
		return false, false
	}
	data, ok := h.readJSONBody(w, r, maxProfileBodyBytes)
	if !ok {
		return false, false
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return true, true
	}
	// The request body must be a JSON object (array/string/number/bool/null
	// is rejected with a clear object message rather than a misleading
	// "dryRun must be a boolean").
	if trimmed[0] != '{' {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body must be a JSON object"))
		return false, false
	}
	var req struct {
		DryRun *bool `json:"dryRun"`
	}
	if err := json.Unmarshal(trimmed, &req); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "dryRun must be a boolean"))
			return false, false
		}
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return false, false
	}
	if req.DryRun == nil {
		return true, true
	}
	return *req.DryRun, true
}

func (h *Handler) handleAdminCleanup(w http.ResponseWriter, r *http.Request, product string) {
	dryRun, ok := h.readDryRunBody(w, r)
	if !ok {
		return
	}
	res, err := h.svc.Cleanup(product, dryRun, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleAdminSweep(w http.ResponseWriter, r *http.Request, product string) {
	dryRun, ok := h.readDryRunBody(w, r)
	if !ok {
		return
	}
	res, err := h.svc.Sweep(product, dryRun, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleAdminReleaseDelete(w http.ResponseWriter, r *http.Request, product, platform, version string) {
	res, err := h.svc.DeleteRelease(product, platform, version, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleAdminReleaseDeleteChannel(w http.ResponseWriter, r *http.Request, product, platform, channel, version string) {
	res, err := h.svc.DeleteChannelRelease(product, platform, channel, version, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
