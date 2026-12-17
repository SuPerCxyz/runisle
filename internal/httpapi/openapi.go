package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"runisle/contracts"
)

type schema = map[string]any

var (
	textSchema       = schema{"type": "string"}
	booleanSchema    = schema{"type": "boolean"}
	nonnegative      = schema{"type": "integer", "minimum": 0, "maximum": 2147483647}
	name             = schema{"type": "string", "minLength": 1, "maxLength": 256}
	role             = stringEnum("admin", "member", "viewer")
	id               = schema{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`}
	versionHeader    = schema{"type": "string", "pattern": `^"[0-9]+"$`}
	quotaSchema      = jsonObject(schema{"project_limit": nonnegative, "object_quota_bytes": schema{"type": "integer", "minimum": 0}})
	userSchema       = jsonObject(schema{"name": name, "role": role}, "name", "role")
	membershipSchema = jsonObject(schema{"role": role, "revoked": booleanSchema,
		"artifact_quota_bytes": schema{"type": "integer", "minimum": 0, "maximum": 10995116277760}}, "role")
	issueKeySchema = jsonObject(schema{"user_id": id, "name": name, "expires_at": schema{"type": "string", "format": "date-time"}},
		"user_id", "name", "expires_at")
	projectUpdateSchema = jsonObject(schema{"name": name, "description": schema{"type": "string", "maxLength": 16384}})
	pathParameter       = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
)

func stringEnum(values ...string) schema {
	return schema{"type": "string", "enum": values}
}

func jsonObject(properties schema, required ...string) schema {
	s := schema{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func schemaReference(name string) schema {
	return schema{"$ref": "#/components/schemas/" + name}
}

func jsonContent(payload schema) schema {
	return schema{"application/json": schema{"schema": payload}}
}

func parameter(key, location string, required bool, value schema) schema {
	return schema{"name": key, "in": location, "required": required, "schema": value}
}

func errorResponse(description string) schema {
	return schema{"description": description, "content": jsonContent(schemaReference("Error"))}
}

func remapLocalRefs(value any, root string) {
	switch value := value.(type) {
	case map[string]any:
		for key, part := range value {
			if ref, ok := part.(string); key == "$ref" && ok && strings.HasPrefix(ref, "#/$defs/") {
				value[key] = root + strings.TrimPrefix(ref, "#")
			} else {
				remapLocalRefs(part, root)
			}
		}
	case []any:
		for _, part := range value {
			remapLocalRefs(part, root)
		}
	}
}

func (s *Server) addAPISchema(component string, value schema) schema {
	ref := schemaReference(component)
	delete(value, "$schema")
	remapLocalRefs(value, ref["$ref"].(string))
	s.apiSchemas[component] = value
	return ref
}

func (s *Server) document(pattern, action, contract string, success int, requiresKey, requiresVersion bool, body schema) {
	method, path, _ := strings.Cut(pattern, " ")
	operationID := action
	if action == "repository_sync_plan" && path == "/api/v1/repositories/{binding}/sync-plans" {
		operationID = "repository_sync_plan_by_repository"
	}
	parameters := []schema{}
	for _, match := range pathParameter.FindAllStringSubmatch(path, -1) {
		pathSchema := id
		if (action == "storage.upload.chunk" || action == "vm.image.chunk") && match[1] == "index" {
			pathSchema = schema{"type": "integer", "minimum": 0, "maximum": 4095}
			if action == "vm.image.chunk" {
				pathSchema["maximum"] = 2047
			}
		}
		parameters = append(parameters, parameter(match[1], "path", true, pathSchema))
	}
	if requiresKey {
		parameters = append(parameters, parameter("Idempotency-Key", "header", true,
			schema{"type": "string", "minLength": 1, "maxLength": 128}))
	}
	if requiresVersion || hasOptionalVersion(action) {
		parameters = append(parameters, parameter("If-Match", "header", requiresVersion, versionHeader))
	}
	responses := schema{strconv.Itoa(success): schema{"description": http.StatusText(success)},
		"default": errorResponse("Request error")}
	operation := schema{"operationId": operationID, "parameters": parameters, "responses": responses}
	if consoleAction(action) {
		operation["security"] = []schema{{"apiKey": []string{}}, {"webSession": []string{}, "webCSRF": []string{}}}
		operation["x-console-resource"] = true
		if action == "operation.get" {
			operation["x-console-controls"] = schema{"can_cancel": booleanSchema, "can_retry": booleanSchema}
		}
	}
	if definition, found := s.schemas.Definition(contract); found {
		operation["description"] = definition.Description
		operation["x-mcp-contract"] = contract
	}
	if body != nil {
		operation["requestBody"] = schema{"required": true, "content": jsonContent(body)}
	}
	if s.api[path] == nil {
		s.api[path] = make(map[string]any)
	}
	s.api[path][strings.ToLower(method)] = operation
	if body == nil {
		s.documentDirectRequest(pattern, action, contract, operation)
	}
	s.documentResponse(action, contract, success, operation)
}

func (s *Server) documentPublic(pattern, action string, success int, handler http.HandlerFunc, mux *http.ServeMux) {
	_, path, _ := strings.Cut(pattern, " ")
	mux.HandleFunc(pattern, handler)
	responses := schema{strconv.Itoa(success): schema{"description": http.StatusText(success)}}
	if action == "readiness" {
		responses["503"] = errorResponse("Database is unavailable")
	}
	if action == "openapi.get" {
		responses["200"].(schema)["content"] = jsonContent(schema{"type": "object"})
		responses["default"] = errorResponse("The description is unavailable")
	}
	s.api[path] = schema{"get": schema{"operationId": action, "security": []any{}, "responses": responses}}
}

func (s *Server) contractSchema(contract string, output bool) schema {
	definition, found := s.schemas.HTTPDefinition(contract)
	if !found {
		s.apiErr = fmt.Errorf("missing OpenAPI contract %s", contract)
		return nil
	}
	raw := definition.Input
	if output {
		raw = definition.Output
	}
	var value schema
	if err := json.Unmarshal(raw, &value); err != nil {
		s.apiErr = fmt.Errorf("decoding OpenAPI contract %s: %w", contract, err)
	}
	return value
}

func omitHTTPFields(value schema, excluded []string) {
	properties, _ := value["properties"].(schema)
	required, _ := value["required"].([]any)
	for _, field := range excluded {
		delete(properties, field)
	}
	required = slices.DeleteFunc(required, func(field any) bool { return slices.Contains(excluded, field.(string)) })
	if len(required) > 0 {
		value["required"] = required
	} else {
		delete(value, "required")
	}
}

func (s *Server) documentContractRequest(operation schema, method, contract string, required bool, excluded ...string) {
	if method == http.MethodDelete {
		return
	}
	value := s.contractSchema(contract, false)
	omitHTTPFields(value, excluded)
	properties, _ := value["properties"].(schema)
	if method != http.MethodGet {
		if len(properties) == 0 && !required {
			return
		}
		requestComponent := operation["operationId"].(string) + ".request"
		if contract == "project_create" {
			requestComponent = "ProjectCreate"
		}
		_, hasRequired := value["required"]
		operation["requestBody"] = schema{"required": required || hasRequired, "content": jsonContent(s.addAPISchema(requestComponent, value))}
		return
	}
	requiredKeys, _ := value["required"].([]any)
	queryNames := make([]string, 0, len(properties))
	for key := range properties {
		queryNames = append(queryNames, key)
	}
	sort.Strings(queryNames)
	for _, key := range queryNames {
		querySchema := properties[key].(schema)
		required := slices.Contains(requiredKeys, any(key))
		if key == "scope" {
			querySchema["$defs"] = value["$defs"]
			ref := s.addAPISchema(operation["operationId"].(string)+".scope", querySchema)
			appendParameter(operation, schema{"name": key, "in": "query", "required": required, "content": jsonContent(ref)})
			continue
		}
		appendParameter(operation, parameter(key, "query", required, querySchema))
	}
}

func appendParameter(operation, item schema) {
	operation["parameters"] = append(operation["parameters"].([]schema), item)
}

func (s *Server) withAPIRequest(pattern, contract string, fields []string, canUseVersion bool) {
	method, path, _ := strings.Cut(pattern, " ")
	operation := s.api[path][strings.ToLower(method)].(schema)
	excluded := append(slices.Clone(fields), "idempotency_key", "expected_version", "approval_token")
	s.documentContractRequest(operation, method, contract, false, excluded...)
	if canUseVersion {
		appendParameter(operation, parameter("If-Match", "header", false, versionHeader))
	}
}

func (s *Server) openAPIDocument() (schema, error) {
	if s.apiErr != nil {
		return nil, s.apiErr
	}
	return schema{
		"openapi": "3.1.0", "info": map[string]string{"title": "RunIsle control plane", "version": "4.0.0"},
		"security": []schema{{"apiKey": []string{}}}, "paths": s.api,
		"components": schema{
			"securitySchemes": schema{"webSession": schema{"type": "apiKey", "in": "cookie", "name": webCookie}, "webCSRF": schema{"type": "apiKey", "in": "header", "name": "X-CSRF-Token"}, "apiKey": schema{"type": "http", "scheme": "bearer"}},
			"schemas":         s.apiSchemas,
		},
	}, nil
}

func (s *Server) openAPI(w http.ResponseWriter, _ *http.Request) {
	document, err := s.openAPIDocument()
	if err != nil {
		s.writeError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, document)
}

func WriteOpenAPI(w io.Writer, schemas *contracts.Registry, log *slog.Logger) error {
	api, _ := registerAPI(nil, schemas, log)
	document, err := api.openAPIDocument()
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(document)
}
