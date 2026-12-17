package httpapi

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"runisle/internal/platform"
	"strconv"
)

func vmManagementState() schema {
	return stringEnum("uploading", "queued", "building", "verifying", "verified", "published", "disabled", "revoked", "failed", "cancelled", "deleting", "delete_failed")
}

func (s *Server) vmImageRoutes(mux *http.ServeMux) {
	const path = "/api/v1/vm-images"
	defs, _ := s.contractSchema("image_catalog_get", true)["$defs"].(schema)
	if metadata, ok := defs["VMMetadata"].(schema); ok {
		// Management also reports deletion progress. These states never reach
		// the published catalogue or its MCP schemas.
		metadata = maps.Clone(metadata)
		fields := maps.Clone(metadata["properties"].(schema))
		fields["state"] = vmManagementState()
		metadata["properties"] = fields
		s.addAPISchema("VMMetadata", metadata)
	} else {
		s.apiErr = fmt.Errorf("missing shared VM metadata schema")
	}
	s.addAPISchema("VMImage", vmResponseSchema())
	s.handle(mux, "GET "+path+"/import-options", "vm.image.options", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		opts, err := s.service.VMImportOptions(r.Context(), r.Actor)
		return response{status: 200, data: opts}, err
	})
	s.handle(mux, "GET "+path, "vm.image.list", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		limit, err := pageSize(r, "limit", 50)
		if err != nil {
			return response{}, err
		}
		q := r.URL.Query()
		items, err := s.service.VMImages(r.Context(), r.Actor, q.Get("cursor"), q.Get("image_id"), limit)
		return response{status: 200, data: items}, err
	})
	s.handle(mux, "GET "+path+"/{id}", "vm.image.get", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		item, err := s.service.VMImage(r.Context(), r.Actor, r.PathValue("id"))
		return response{200, item, item.Version}, err
	})
	s.handle(mux, "GET "+path+"/{id}/deletion", "vm.image.deletion", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		d, err := s.service.VMDeletionPreview(r.Context(), r.Actor, r.PathValue("id"))
		return response{200, d, d.Version}, err
	})
	s.handle(mux, "DELETE "+path+"/{id}", "vm.image.delete", "", 202, true, true, nil, func(_ http.ResponseWriter, r request) (response, error) {
		version, err := r.matchVersion(true)
		if err != nil {
			return response{}, err
		}
		v, err := s.service.DeleteVMImage(r.Context(), r.command(), r.PathValue("id"), *version)
		return response{202, v, v.Version}, err
	})
	for _, action := range []string{"import", "build"} {
		s.handle(mux, "POST "+path+"/"+action+"s", "vm.image."+action, "", 201, true, false, vmCreateSchema(action), func(_ http.ResponseWriter, r request) (response, error) {
			kind := "custom"
			if action == "import" {
				kind = "base"
				if r.Actor.Role != "admin" {
					return response{}, platform.Forbidden()
				}
			}
			in, err := body[platform.VMCreate](r)
			if err != nil {
				return response{}, err
			}
			item, err := s.service.CreateVMImage(r.Context(), r.command(), kind, in)
			return response{201, item, item.Version}, err
		})
	}
	s.handleSized(mux, "PUT "+path+"/{id}/chunks/{index}", "vm.image.chunk", "", 200, false, false, nil, platform.VMChunkSize, s.putVMChunk)
	for _, action := range []string{"edit", "complete", "retry", "cancel", "revalidate", "publish", "disable", "revoke", "rollback"} {
		route := "POST " + path + "/{id}/" + action
		definition := jsonObject(schema{})
		status := 200
		if action == "edit" {
			route = "PATCH " + path + "/{id}"
			definition = jsonObject(vmMetadataFields(), "description", "purpose", "preferences", "tags")
		}
		if action == "retry" {
			definition = jsonObject(schema{"auto_cleanup": booleanSchema})
		}
		if action == "complete" {
			status = 202
		}
		s.handle(mux, route, "vm.image."+action, "", status, true, true, definition, func(_ http.ResponseWriter, r request) (response, error) {
			version, err := r.matchVersion(true)
			if err != nil {
				return response{}, err
			}
			var fields platform.VMAttributes
			autoCleanup := false
			if action == "edit" {
				fields, err = body[platform.VMAttributes](r)
			} else if action == "retry" {
				input, decodeErr := body[struct {
					AutoCleanup bool `json:"auto_cleanup"`
				}](r)
				err = decodeErr
				autoCleanup = input.AutoCleanup
			} else {
				_, err = body[struct{}](r)
			}
			if err != nil {
				return response{}, err
			}
			item, err := s.service.ChangeVMImage(r.Context(), r.command(), r.PathValue("id"), action, *version, fields, autoCleanup)
			return response{status, item, item.Version}, err
		})
	}
}
func (s *Server) putVMChunk(_ http.ResponseWriter, r request) (response, error) {
	raw := r.PathValue("index")
	index, err := strconv.Atoi(raw)
	if err != nil || index < 0 || strconv.Itoa(index) != raw || len(r.Header.Values("X-Chunk-SHA256")) != 1 || r.Header.Get("Content-Type") != "application/octet-stream" {
		return response{}, platform.Invalid("Invalid chunk envelope.")
	}
	q := r.URL.Query()
	if len(q["part"]) != 1 || len(q["progress"]) > 1 || q.Get("progress") != "" && q.Get("progress") != "compact" {
		return response{}, platform.Invalid("Invalid chunk parameters.")
	}
	// One bounded allocation per PUT. Reading one extra byte detects
	// oversized bodies even if the client streams without a length.
	data := make([]byte, platform.VMChunkSize+1)
	n, err := io.ReadFull(r.Body, data)
	if err != io.ErrUnexpectedEOF || n == 0 {
		return response{}, platform.Invalid("Invalid or oversized chunk.")
	}
	item, err := s.service.WriteVMChunk(r.Context(), r.command(), r.PathValue("id"), q.Get("part"), index, r.Header.Get("X-Chunk-SHA256"), data[:n])
	if q.Get("progress") == "compact" {
		item.OmitChunkDigests()
	}
	return response{200, item, item.Version}, err
}
func vmDeclarationFields() schema {
	label := schema{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$"}
	optionalLabel := schema{"type": "string", "pattern": "^([A-Za-z0-9][A-Za-z0-9._+-]{0,63})?$"}
	return schema{"declared_distribution": optionalLabel, "declared_distribution_version": optionalLabel,
		"declared_languages": schema{"type": "array", "items": closedObject(schema{"name": label, "version": label}, nil), "maxItems": 32, "uniqueItems": true},
		"release_notes":      schema{"type": "string", "maxLength": 1024}}
}
func vmMetadataFields() schema {
	fields := vmBaseMetadata()
	maps.Copy(fields, vmDeclarationFields())
	return fields
}
func vmBaseMetadata() schema {
	labels := schema{"type": "array", "items": schema{"type": "string", "minLength": 1, "maxLength": 64}, "maxItems": 16}
	return schema{"description": schema{"type": "string", "maxLength": 1024}, "purpose": schema{"type": "string", "maxLength": 128}, "tags": labels, "preferences": labels}
}
func vmCreateSchema(action string) schema {
	fields := vmMetadataFields()
	fields["name"] = schema{"type": "string", "minLength": 1, "maxLength": 128}
	fields["image_id"] = id
	fields["runtime_instance_id"] = id
	file := func(minimum, maximum int64) schema {
		return jsonObject(schema{"name": name, "size_bytes": schema{"type": "integer", "minimum": minimum, "maximum": maximum}, "sha256": digestSchema}, "name", "size_bytes")
	}
	if action == "import" {
		fields["source"] = file(16<<20, 8<<30)
		fields["source"].(schema)["properties"].(schema)["name"] = stringEnum("root.ext4")
		fields["kernel"] = file(platform.VMKernelMin, platform.VMKernelMax)
		fields["kernel"].(schema)["properties"].(schema)["name"] = stringEnum("vmlinux")
		fields["min_rootfs_bytes"] = schema{"type": "integer", "minimum": 16 << 20, "maximum": int64(8 << 30)}
		fields["kernel_revision_id"] = id
		fields["auto_cleanup"] = booleanSchema
		object := jsonObject(fields, "name", "source")
		object["not"] = schema{"required": []string{"kernel", "kernel_revision_id"}}
		return object
	}
	fields["parent_revision_id"] = id
	fields["packages"] = schema{"type": "array", "items": file(1, 64<<20), "maxItems": 8}
	fields["script"] = schema{"type": "string", "minLength": 1, "maxLength": 16384, "writeOnly": true}
	return jsonObject(fields, "name", "parent_revision_id", "script")
}

const vmProbeVersionPattern = `^[0-9]+(?:\.[0-9]+){0,3}(?:_[0-9]+|p[0-9]+|[-+][0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$`

func vmDesktopSchema() schema {
	return closedObject(schema{
		"available":       booleanSchema,
		"environments":    schema{"type": "array", "minItems": 0, "maxItems": 10, "uniqueItems": true, "items": stringEnum("gnome", "kde", "xfce", "lxde", "mate", "cinnamon", "budgie", "sway", "i3", "openbox")},
		"display_servers": schema{"type": "array", "minItems": 0, "maxItems": 2, "uniqueItems": true, "items": stringEnum("x11", "wayland")},
	}, nil)
}

func vmBrowserSupportSchema(executable bool) schema {
	required := schema{
		"name":   stringEnum("chrome", "chromium", "chromium-headless-shell", "firefox", "webkit", "edge"),
		"source": stringEnum("system", "playwright"),
	}
	if executable {
		required["executable_path"] = schema{"type": "string", "maxLength": 4096, "pattern": `^/[^\u0000\r\n]*$`}
	}
	optional := schema{
		"version":         schema{"type": "string", "maxLength": 64, "pattern": vmProbeVersionPattern},
		"bundle_revision": schema{"type": "string", "maxLength": 16, "pattern": `^[0-9]{1,16}$`},
	}
	items := closedObject(required, optional)
	return closedObject(schema{
		"supported": booleanSchema,
		"items":     schema{"type": "array", "minItems": 0, "maxItems": 32, "items": items},
	}, nil)
}

func vmResponseSchema() schema {
	part := closedObject(schema{"name": name, "size_bytes": positiveInteger, "missing_chunks": arraySchema(nonnegative)}, schema{"sha256": digestSchema, "chunk_sha256": schema{"type": "object", "additionalProperties": digestSchema}})
	tool := closedObject(schema{"name": name, "version": name, "executable_path": textSchema, "default_active": booleanSchema}, nil)
	platformFields := closedObject(schema{"os": name, "architecture": name}, schema{"distribution": textSchema, "distribution_version": textSchema, "libc": textSchema})
	required := schema{"template_revision_id": id, "image_id": id, "revision_number": positiveInteger, "name": name, "kind": stringEnum("base", "custom"), "owner_id": id, "runtime_instance_id": id,
		"state": vmManagementState(), "is_current": booleanSchema, "version": positiveInteger,
		"packages": arraySchema(part), "chunk_size": positiveInteger, "created_at": dateTimeSchema, "updated_at": dateTimeSchema, "measured_tools": arraySchema(tool), "actions": arraySchema(textSchema)}
	for k, v := range vmBaseMetadata() {
		required[k] = v
	}
	optional := schema{"kernel_revision_id": id, "min_rootfs_bytes": positiveInteger, "parent_revision_id": id, "source": part, "kernel": part, "kernel_source": stringEnum("platform", "uploaded", "reused"), "guest_kernel": textSchema, "kernel_size_bytes": positiveInteger, "kernel_sha256": digestSchema, "expires_at": dateTimeSchema, "verified_at": dateTimeSchema, "verification_expires_at": dateTimeSchema, "rootfs_sha256": digestSchema, "probe_sha256": digestSchema, "cold_boots": positiveInteger, "size_bytes": positiveInteger, "platform": platformFields, "desktop": vmDesktopSchema(), "browsers": vmBrowserSupportSchema(true), "error_code": textSchema, "auto_cleanup": booleanSchema}
	optional["vm_metadata"] = schemaReference("VMMetadata")
	maps.Copy(optional, vmDeclarationFields())
	return closedObject(required, optional)
}
