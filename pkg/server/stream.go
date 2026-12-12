package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/cheetahbyte/soma/internal/trace"
	_ "github.com/cheetahbyte/soma/pkg/provider/chat"
	_ "github.com/cheetahbyte/soma/pkg/provider/openai"
	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	var body wire.StreamRequest
	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, false, fmt.Errorf("soma: invalid stream request: %w", err))
		return
	}
	if body.Upstream == "" || body.Request.Model == "" {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: upstream and model are required"))
		return
	}
	p, _, pc, status, err := s.upstream(body.Upstream)
	if err != nil {
		writeError(w, status, fromUpstream(status, pc), err)
		return
	}
	missing, release, err := s.blobs.acquire(body.Blobs)
	if err != nil {
		writeError(w, http.StatusBadRequest, false, err)
		return
	}
	if len(missing) > 0 {
		writeMissing(w, missing)
		return
	}
	defer release()
	tracked := false
	if h, ok := p.(soma.ConversationHolder); ok && h.HoldsConversation() && len(body.Request.Tools) > 0 {
		if body.Request.SessionID == "" {
			writeError(w, http.StatusBadRequest, false, errors.New("soma: sessionId is required for a conversation-holding upstream"))
			return
		}
		tracked = true
	}
	key := runKey{body.Upstream, body.Request.SessionID}
	req := soma.Request{Model: body.Request.Model, System: body.Request.System, Messages: body.Request.Messages,
		Thinking: body.Request.Thinking, SessionID: body.Request.SessionID, Epoch: body.Request.Epoch,
		LoadBlob: s.blobs.loader(body.Blobs)}
	for _, tool := range body.Request.Tools {
		req.Tools = append(req.Tools, soma.ToolSpec{Name: tool.Name, Description: tool.Description, Schema: tool.Schema})
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		writeError(w, http.StatusInternalServerError, false, err)
		return
	}
	stream := hex.EncodeToString(id[:])
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if tc, ok := trace.ParseTraceparent(r.Header.Get(wire.HeaderTraceparent)); ok {
		ctx = trace.WithContext(ctx, tc)
	}
	exp := s.o.Exporter
	if exp == nil {
		exp = trace.DefaultExporter()
	}
	rec := trace.NewRecorder(ctx, exp)
	spanAttrs := []trace.Attr{
		trace.String(trace.AttrGenAIOperation, "chat"),
		trace.String(trace.AttrSomaUpstream, body.Upstream),
		trace.String(trace.AttrSomaAPI, pc.API),
		trace.String(trace.AttrGenAIRequestModel, req.Model),
		trace.String(trace.AttrSomaSessionID, req.SessionID),
	}
	if s.o.User != "" {
		spanAttrs = append(spanAttrs, trace.String(trace.AttrSomaUser, s.o.User))
	}
	if req.Thinking != "" {
		spanAttrs = append(spanAttrs, trace.String(trace.AttrSomaThinking, req.Thinking))
	}
	ctx, span := rec.Start(ctx, "soma.stream", trace.KindServer, spanAttrs...)
	req.Traceparent = span.Context().Traceparent()
	l := &live{cancel: cancel}
	s.mu.Lock()
	s.streams[stream] = l
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, stream)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	write := func(line wire.Line) error {
		if err := enc.Encode(line); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	if err := write(wire.Line{Stream: stream}); err != nil {
		return
	}
	if tracked {
		var restart bool
		p, restart = s.begin(key, l, p)
		if body.AfterFailedStream || restart {
			abandon(p, key.session)
		}
	}
	ctx = s.withLimits(ctx, body.Upstream, pc.API, p)
	lines := make(chan wire.Line, 64)
	finished := make(chan struct{})
	quit := make(chan struct{})
	var streamErr error
	go func() {
		defer close(finished)
		send := func(line wire.Line) {
			select {
			case lines <- line:
			case <-quit:
			}
		}
		began := time.Now()
		var ttftMS int64
		gotFirst := false
		m, err := p.Stream(ctx, req, func(d soma.Delta) {
			if !gotFirst && d.Kind != soma.DeltaNotice {
				gotFirst = true
				ttftMS = time.Since(began).Milliseconds()
			}
			send(wire.Line{Delta: &wire.Delta{Kind: string(d.Kind), Text: d.Text}})
		})
		elapsedMS := time.Since(began).Milliseconds()
		streamErr = err
		if hasTokens(m.Usage) {
			s.usage.record(usageEntry(body.Upstream, pc.API, req, m, span.TraceID, span.SpanID, span.ParentSpanID, ttftMS, elapsedMS))
		}
		var endAttrs []trace.Attr
		if gotFirst {
			endAttrs = append(endAttrs, trace.Int64(trace.AttrSomaTTFTMS, ttftMS))
		}
		if m.StopReason != "" {
			endAttrs = append(endAttrs, trace.String(trace.AttrGenAIFinishReason, string(m.StopReason)))
		}
		if u := m.Usage; u != nil {
			endAttrs = append(endAttrs,
				trace.Int(trace.AttrGenAIInputTokens, u.Input),
				trace.Int(trace.AttrGenAIOutputTokens, u.Output),
				trace.Int(trace.AttrGenAICacheReadTokens, u.CacheRead),
				trace.Int(trace.AttrGenAICacheCreationTokens, u.CacheWrite),
			)
			if u.Cost > 0 {
				endAttrs = append(endAttrs, trace.Float64(trace.AttrSomaCostUSD, u.Cost))
			}
		}
		rec.End(span, err, endAttrs...)
		rec.Flush()
		send(wire.Line{Done: true, Message: &m, Error: encodeError(err, true)})
	}()
	delivered := false
	defer func() {
		cancel()
		close(quit)
		<-finished
		if tracked {
			s.end(key, l, p, delivered, streamErr)
		}
	}()
	timer := time.NewTimer(s.o.KeepAlive)
	defer timer.Stop()
	for {
		select {
		case line := <-lines:
			if err := write(line); err != nil {
				return
			}
			if line.Done {
				delivered = true
				return
			}
			timer.Reset(s.o.KeepAlive)
		case <-timer.C:
			if err := write(wire.Line{KeepAlive: true}); err != nil {
				return
			}
			timer.Reset(s.o.KeepAlive)
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) abort(w http.ResponseWriter, r *http.Request) {
	var body wire.Abort
	if err := decode(r, &body); err != nil || body.Stream == "" {
		writeError(w, http.StatusBadRequest, false, errors.New("soma: abort requires stream in one JSON object"))
		return
	}
	s.mu.Lock()
	l := s.streams[body.Stream]
	if l != nil {
		l.aborted = true
	}
	s.mu.Unlock()
	if l == nil {
		writeError(w, http.StatusNotFound, false, fmt.Errorf("soma: stream %q is not in progress", body.Stream))
		return
	}
	l.cancel()
	w.WriteHeader(http.StatusNoContent)
}
