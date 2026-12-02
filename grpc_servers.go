package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/events"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimedefault"
)

type runtimeServer struct {
	runtimedefault.Server
	manifest *pluginv1.PluginManifest
	app      *App
}

func (s *runtimeServer) GetManifest(_ context.Context, _ *pluginv1.GetManifestRequest) (*pluginv1.GetManifestResponse, error) {
	return &pluginv1.GetManifestResponse{Manifest: s.manifest}, nil
}

func (s *runtimeServer) Configure(_ context.Context, req *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	s.app.ApplyConfigEntries(req.GetConfig())
	return &pluginv1.ConfigureResponse{}, nil
}

type eventConsumerServer struct {
	pluginv1.UnimplementedEventConsumerServer
	app *App
}

func (s *eventConsumerServer) HandleEvent(_ context.Context, req *pluginv1.HandleEventRequest) (*pluginv1.HandleEventResponse, error) {
	switch req.GetEventName() {
	case events.CatalogLibraryChanged, events.CatalogItemChanged, events.ScanCompleted:
		s.app.ScheduleDebouncedEventSync(req.GetEventId(), req.GetEventName())
		s.app.NotifyAutomateCatalogEvent(req.GetEventName())
	case events.SessionStopped:
		var ev events.SessionEvent
		if err := events.Decode(req.GetPayload(), &ev); err == nil && ev.History != nil {
			s.app.HandleSiloSessionStopped(ev.History)
		}
	}
	return &pluginv1.HandleEventResponse{}, nil
}

type httpRoutesServer struct {
	pluginv1.UnimplementedHttpRoutesServer
	mux *http.ServeMux
}

func (s *httpRoutesServer) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	target := req.GetPath()
	if target == "" {
		target = "/"
	}
	if q := req.GetQuery(); q != nil {
		vals := url.Values{}
		for k, v := range q.AsMap() {
			switch typed := v.(type) {
			case string:
				vals.Add(k, typed)
			case []any:
				for _, item := range typed {
					vals.Add(k, fmt.Sprint(item))
				}
			default:
				vals.Add(k, fmt.Sprint(typed))
			}
		}
		if encoded := vals.Encode(); encoded != "" {
			target += "?" + encoded
		}
	}

	httpReq := httptest.NewRequest(req.GetMethod(), target, bytes.NewReader(req.GetBody())).WithContext(ctx)
	for k, v := range req.GetHeaders() {
		httpReq.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httpReq)

	respHeaders := make(map[string]string)
	for k, vals := range rec.Header() {
		if len(vals) > 0 {
			respHeaders[k] = strings.Join(vals, ", ")
		}
	}

	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(rec.Code),
		Headers:    respHeaders,
		Body:       rec.Body.Bytes(),
	}, nil
}
