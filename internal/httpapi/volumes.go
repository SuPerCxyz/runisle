package httpapi

import (
	"net/http"
	"time"

	"runisle/internal/platform"
)

func (s *Server) volumeRoutes(mux *http.ServeMux) {
	const root = "/api/v1/volumes"
	s.handle(mux, "GET "+root, "volume.list", "", 200, false, false, nil, s.listVolumes)
	s.handle(mux, "GET "+root+"/{id}", "volume.get", "", 200, false, false, nil, s.getVolume)
	s.handle(mux, "POST "+root, "volume.create", "volume_create", 202, true, false, jsonObject(schema{"name": textSchema, "size_mb": localVolumeSize, "storage_profile_id": id}, "name", "size_mb"), s.volumeAction("create"))
	s.handle(mux, "PATCH "+root+"/{id}", "volume.extend", "", 202, true, true, jsonObject(schema{"size_mb": localVolumeSize}, "size_mb"), s.volumeAction("extend"))
	for _, action := range []string{"backup", "restore"} {
		s.handle(mux, "POST "+root+"/{id}/"+action, "volume."+action, "", 202, true, true, jsonObject(schema{"name": textSchema}, "name"), s.volumeAction(action))
	}
	s.handle(mux, "POST "+root+"/{id}/verify", "volume.verify", "", 202, true, true, nil, s.volumeAction("verify"))
	s.handle(mux, "DELETE "+root+"/{id}", "volume.delete", "volume_delete", 202, true, true, nil, s.volumeAction("delete"))
	s.handle(mux, "POST "+root+"/{id}/attachments", "volume.attach", "volume_attach", 202, true, false, jsonObject(schema{"sandbox_id": id, "mount_path": stringEnum(".")}, "sandbox_id"), s.volumeAttachment)
	s.handle(mux, "DELETE "+root+"/{id}/attachments/{sandbox}", "volume.detach", "volume_detach", 200, true, false, nil, s.volumeAttachment)
	s.handle(mux, "PATCH "+root+"/{id}/retention", "volume.retention", "", 200, true, true, jsonObject(schema{"retain_until": dateTimeSchema}, "retain_until"), s.retainVolume)
	s.handle(mux, "POST "+root+"/{id}/deletion-grant", "volume.grant", "", 200, true, true, nil, s.retainVolume)
}

var localVolumeSize = schema{"type": "integer", "minimum": 64, "maximum": 8192}

func localVolumeSchema() schema {
	return closedObject(schema{"volume_id": id, "name": textSchema, "project_id": nullable(id), "storage_profile_id": id,
		"state": textSchema, "size_mb": localVolumeSize, "persistent": booleanSchema, "backup": booleanSchema, "source_id": nullable(id),
		"sha256": nullable(textSchema), "generation": unsignedInteger, "fencing_epoch": unsignedInteger, "attached_sandbox_id": nullable(id),
		"observed_mount_state": nullable(textSchema), "operation_id": nullable(id), "retain_until": dateTimeSchema, "verified_size_mb": unsignedInteger, "version": positiveInteger}, nil)
}

func (s *Server) listVolumes(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	q := r.URL.Query()
	page, err := s.service.ListVolumes(r.Context(), r.Actor, q.Get("project_id"), q.Get("cursor"), limit)
	return response{status: 200, data: page}, err
}

func (s *Server) getVolume(_ http.ResponseWriter, r request) (response, error) {
	v, err := s.service.GetVolume(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: v, version: v.Version}, err
}

func (s *Server) volumeAction(action string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		version, err := r.matchVersion(action != "create")
		if err != nil {
			return response{}, err
		}
		var input platform.VolumeInput
		switch action {
		case "create":
			input, err = body[platform.VolumeInput](r)
		case "backup", "restore":
			var item struct {
				Name string `json:"name"`
			}
			item, err = body[struct {
				Name string `json:"name"`
			}](r)
			input.Name = item.Name
		case "extend":
			var item struct {
				SizeMiB int `json:"size_mb"`
			}
			item, err = body[struct {
				SizeMiB int `json:"size_mb"`
			}](r)
			input.SizeMiB = item.SizeMiB
		default:
			if r.ContentLength != 0 {
				_, err = body[struct{}](r)
			}
		}
		if err != nil {
			return response{}, err
		}
		op, err := s.service.VolumeAction(r.Context(), r.command(), action, r.PathValue("id"), input, version)
		return response{status: 202, data: op, version: op.Version}, err
	}
}

func (s *Server) volumeAttachment(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	sandbox, path, status := r.PathValue("sandbox"), "", 200
	attach := r.Method == http.MethodPost
	if attach {
		input, err := body[struct {
			Sandbox string `json:"sandbox_id"`
			Path    string `json:"mount_path"`
		}](r)
		if err != nil {
			return response{}, err
		}
		sandbox, path, status = input.Sandbox, input.Path, 202
	} else if r.ContentLength != 0 {
		if _, err := body[struct{}](r); err != nil {
			return response{}, err
		}
	}
	op, err := s.service.VolumeAttachment(r.Context(), r.command(), r.PathValue("id"), sandbox, path, attach, version)
	return response{status: status, data: op, version: op.Version}, err
}

func (s *Server) retainVolume(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	grant := r.Method == http.MethodPost
	var until time.Time
	if grant {
		if r.ContentLength != 0 {
			if _, err := body[struct{}](r); err != nil {
				return response{}, err
			}
		}
	} else {
		input, err := body[struct {
			Until time.Time `json:"retain_until"`
		}](r)
		if err != nil {
			return response{}, err
		}
		until = input.Until
	}
	v, err := s.service.RetainVolume(r.Context(), r.command(), r.PathValue("id"), *version, until, grant)
	return response{status: 200, data: v, version: v.Version}, err
}
