package httpapi

import (
	"net/http"

	"runisle/internal/runtime"
)

func (s *Server) nativeHostRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/hosts", "host.list", "", 200, false, false, nil, s.listNativeHosts)
	s.handle(mux, "GET /api/v1/hosts/{id}", "host.get", "", 200, false, false, nil, s.getNativeHost)
	s.handle(mux, "POST /api/v1/hosts/{id}/probe", "host.probe", "", 200, true, false,
		jsonObject(schema{}), s.probeNativeHost)
	s.handle(mux, "PATCH /api/v1/hosts/{id}/scheduling", "host.scheduling", "", 200, true, true,
		jsonObject(schema{"scheduling": stringEnum("active", "draining", "maintenance")}, "scheduling"), s.setNativeHostScheduling)
	s.handle(mux, "PATCH /api/v1/hosts/{id}/limits", "host.limits", "", 200, true, true,
		jsonObject(schema{
			"max_guests":    schema{"type": "integer", "minimum": 1, "maximum": 256},
			"max_vcpu":      schema{"type": "integer", "minimum": 1, "maximum": 8},
			"max_memory_mb": schema{"type": "integer", "minimum": 128, "maximum": 16384},
			"max_disk_mb":   schema{"type": "integer", "minimum": 512, "maximum": 1048576},
		}, "max_guests", "max_vcpu", "max_memory_mb", "max_disk_mb"), s.setNativeHostLimits)
}

func (s *Server) listNativeHosts(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	page, err := s.service.ListNativeHosts(r.Context(), r.Actor, r.URL.Query().Get("cursor"), limit)
	return response{status: http.StatusOK, data: page}, err
}

func (s *Server) getNativeHost(_ http.ResponseWriter, r request) (response, error) {
	host, err := s.service.GetNativeHost(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: http.StatusOK, data: host, version: host.Version}, err
}

func (s *Server) probeNativeHost(_ http.ResponseWriter, r request) (response, error) {
	if _, err := body[struct{}](r); err != nil {
		return response{}, err
	}
	host, err := s.service.ProbeNativeHost(r.Context(), r.command(), r.PathValue("id"))
	return response{status: http.StatusOK, data: host, version: host.Version}, err
}

func (s *Server) setNativeHostScheduling(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		Scheduling string `json:"scheduling"`
	}](r)
	if err != nil {
		return response{}, err
	}
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	host, err := s.service.SetNativeHostScheduling(r.Context(), r.command(), r.PathValue("id"), input.Scheduling, *version)
	return response{status: http.StatusOK, data: host, version: host.Version}, err
}

func (s *Server) setNativeHostLimits(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		MaxGuests   int `json:"max_guests"`
		MaxVCPU     int `json:"max_vcpu"`
		MaxMemoryMB int `json:"max_memory_mb"`
		MaxDiskMB   int `json:"max_disk_mb"`
	}](r)
	if err != nil {
		return response{}, err
	}
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	host, err := s.service.SetNativeHostLimits(r.Context(), r.command(), r.PathValue("id"),
		runtime.NativeHostLimits{MaxGuests: input.MaxGuests, MaxVCPU: input.MaxVCPU, MaxMemoryMB: input.MaxMemoryMB, MaxDiskMB: input.MaxDiskMB}, *version)
	return response{status: http.StatusOK, data: host, version: host.Version}, err
}
