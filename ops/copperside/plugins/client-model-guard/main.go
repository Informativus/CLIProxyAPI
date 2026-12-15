package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef struct {
    uint32_t abi_version;
    void* host_ctx;
    int (*call)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
    void (*free_buffer)(void*, size_t);
} cliproxy_host_api;
typedef struct {
    uint32_t abi_version;
    int (*call)(char*, uint8_t*, size_t, cliproxy_buffer*);
    void (*free_buffer)(void*, size_t);
    void (*shutdown)(void);
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static inline void init_plugin(cliproxy_plugin_api* p, uint32_t version) {
    p->abi_version = version;
    p->call = cliproxyPluginCall;
    p->free_buffer = cliproxyPluginFree;
    p->shutdown = cliproxyPluginShutdown;
}
static inline void host_log(cliproxy_host_api* h, uint8_t* data, size_t len) {
    if (!h || !h->call || !h->free_buffer) return;
    cliproxy_buffer result = {0};
    h->call(h->host_ctx, "host.log", data, len, &result);
    if (result.ptr) h->free_buffer(result.ptr, result.len);
}
*/
import "C"

import (
	"errors"
	"unsafe"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var host C.cliproxy_host_api

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(h *C.cliproxy_host_api, p *C.cliproxy_plugin_api) C.int {
	if h == nil || p == nil || h.abi_version != C.uint32_t(pluginabi.ABIVersion) {
		return 1
	}
	host = *h
	C.init_plugin(p, C.uint32_t(pluginabi.ABIVersion))
	return 0
}

func hostLog(level, message string, fields map[string]string) {
	data, err := json.Marshal(map[string]any{"level": level, "message": message, "fields": fields})
	if err == nil {
		C.host_log(&host, (*C.uint8_t)(unsafe.Pointer(&data[0])), C.size_t(len(data)))
	}
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, data *C.uint8_t, size C.size_t, out *C.cliproxy_buffer) C.int {
	if method == nil || out == nil || (size != 0 && data == nil) || size > 1<<31-1 {
		return 1
	}
	result, err := dispatch(C.GoString(method), C.GoBytes(unsafe.Pointer(data), C.int(size)))
	var response []byte
	if err != nil {
		response, _ = json.Marshal(pluginabi.Envelope{Error: &pluginabi.Error{Code: "plugin_error", Message: err.Error()}})
	} else {
		response, _ = json.Marshal(map[string]any{"ok": true, "result": result})
	}
	out.ptr = C.CBytes(response)
	out.len = C.size_t(len(response))
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) { C.free(ptr) }

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() { current.Store(nil) }

func dispatch(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid registration request")
		}
		next, err := parsePolicy(req.ConfigYAML)
		if err != nil {
			if current.Load() == nil {
				return nil, err
			}
			// A failed registration removes the interceptor from the host snapshot.
			hostLog("error", "client-model-guard: keeping previous rules: "+err.Error(), nil)
		} else {
			current.Store(&next)
		}
		return map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata": pluginapi.Metadata{
				Name: "client-model-guard", Version: "0.2.0", Author: "Copperside",
				GitHubRepository: "https://github.com/Informativus/CLIProxyAPI",
			},
			"capabilities": map[string]bool{
				"management_api":                       true,
				"request_interceptor":                  true,
				"request_interceptor_omit_body_before": true,
				"request_interceptor_omit_body_after":  true,
			},
		}, nil
	case pluginabi.MethodManagementRegister:
		return registerManagement(), nil
	case pluginabi.MethodManagementHandle:
		var req pluginapi.ManagementRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid management request")
		}
		return handleManagement(req), nil
	case pluginabi.MethodRequestInterceptBefore:
		var req pluginapi.RequestInterceptRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid interception request")
		}
		return intercept(&req), nil
	case pluginabi.MethodRequestInterceptAfter, pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return struct{}{}, nil
	default:
		return nil, errors.New("unsupported method")
	}
}
