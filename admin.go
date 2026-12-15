package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/reconcile"
	"github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/vfs"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// Silo enforces each route's admin access before dispatching the RPC.
type adminServer struct {
	pluginv1.UnimplementedHttpRoutesServer
	runtime *runtimeServer
}

func adminJSON(status int32, data any) (*pluginv1.HandleHTTPResponse, error) {
	body, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return &pluginv1.HandleHTTPResponse{StatusCode: status, Body: body, Headers: map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store"}}, nil
}

func (s *adminServer) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	rt := s.runtime
	rt.mu.RLock()
	engine, r, client := rt.engine, rt.reconciler, rt.client
	rt.mu.RUnlock()
	if engine == nil || r == nil || client == nil {
		return adminJSON(503, map[string]string{"error": "Shokolo is not configured"})
	}
	store := r.Store()
	query := req.GetQuery().GetFields()
	var err error
	switch req.GetMethod() + " " + req.GetPath() {
	case "GET /status":
		var last json.RawMessage
		if _, err = store.Get("last_reconcile", &last); err != nil {
			break
		}
		var count int
		count, err = store.RefreshCount(ctx)
		if err != nil {
			break
		}
		var failures map[string]string
		failures, err = store.RefreshErrors(ctx)
		if err != nil {
			break
		}
		probe, cancel := context.WithTimeout(ctx, shokoUserReportTimeout)
		defer cancel()
		version, versionErr := client.Version(probe)
		status := map[string]any{
			"signalr":        rt.liveReport(),
			"animap":         rt.animapReport(),
			"shoko_user":     rt.shokoUserReport(probe),
			"shoko_version":  version.Server,
			"last_reconcile": last,
			"refresh_queue":  map[string]any{"pending": count, "errors": failures},
		}
		if versionErr != nil {
			status["version_error"] = "Shoko version unavailable"
		}
		return adminJSON(200, status)
	case "GET /plan/diff", "GET /diagnostics":
		live := query["live"].GetStringValue()
		if live != "" && live != "false" && live != "true" {
			return adminJSON(400, map[string]string{"error": "live must be true or false"})
		}
		review := req.GetPath() == "/diagnostics"
		var report reconcile.Report
		report, err = engine.Inspect(ctx, live == "true", !review, review)
		if errors.Is(err, reconcile.ErrPreviewChanged) {
			return adminJSON(409, map[string]string{"error": err.Error()})
		}
		if errors.Is(err, reconcile.ErrNoSnapshot) {
			return adminJSON(409, map[string]string{"error": "No committed snapshot. Reconcile or use ?live=true."})
		}
		if err == nil {
			if review {
				return adminJSON(200, map[string]any{"diagnostics": report.Diagnostics, "source": report.Source})
			}
			return adminJSON(200, report)
		}
	case "GET /slots":
		scope := query["scope"].GetStringValue()
		var slots state.SlotLedger
		slots, err = store.Slots()
		if err != nil {
			break
		}
		items := []state.Slot{}
		for _, slot := range slots {
			if scope == "" || scope == slot.Scope {
				items = append(items, slot)
			}
		}
		slices.SortFunc(items, func(a, b state.Slot) int {
			return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Number, b.Number))
		})
		return adminJSON(200, map[string]any{"slots": items})
	case "POST /slots/reseed":
		body := struct {
			Scope *string `json:"scope"`
		}{Scope: new(string)}
		if data := bytes.TrimSpace(req.GetBody()); len(data) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			if data[0] != '{' || decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Scope == nil {
				return adminJSON(400, map[string]string{"error": "expected an optional slot scope"})
			}
		}
		scope := *body.Scope
		if !reconcile.ValidReseedScope(scope) {
			return adminJSON(400, map[string]string{"error": "expected an optional slot scope"})
		}
		if rt.backgroundCrawlRunning() {
			return adminJSON(409, map[string]string{"error": reconcile.ErrCrawlPending.Error()})
		}
		var out reconcile.Outcome
		out, err = engine.StepWithReseed(ctx, scheduledStepBudget, false, &scope)
		if errors.Is(err, reconcile.ErrCrawlPending) {
			return adminJSON(409, map[string]string{"error": err.Error()})
		}
		if err == nil {
			if !out.Complete {
				rt.continueCrawl(engine, false)
				return adminJSON(202, map[string]any{"complete": false, "scope": scope})
			}
			return adminJSON(200, map[string]any{"complete": true, "scope": scope, "failures": len(out.Result.Failures)})
		}
	case "PUT /slots":
		var edit state.SlotEdit
		decoder := json.NewDecoder(bytes.NewReader(req.GetBody()))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&edit) != nil || decoder.Decode(new(any)) != io.EOF {
			return adminJSON(400, map[string]string{"error": "expected one slot edit"})
		}
		err = r.WithExclusive(ctx, func(locked *vfs.Reconciler) error {
			return locked.Store().Update(ctx, func(tx *state.Tx) error { return tx.EditSlot(edit) })
		})
		if errors.Is(err, state.ErrInvalidSlot) {
			return adminJSON(400, map[string]string{"error": err.Error()})
		}
		if err == nil {
			return adminJSON(200, map[string]bool{"reconcile_required": true})
		}
	default:
		return adminJSON(404, map[string]string{"error": "unknown admin route"})
	}
	return adminJSON(500, map[string]string{"error": "Shokolo could not read or update the requested state"})
}

// plan always runs in memory. --dry-run is accepted to make that explicit.
func runPlan(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	path := flags.String("config", "", "path to a JSON connection config")
	flags.Bool("dry-run", true, "preview without applying changes")
	diff := flags.Bool("diff", false, "compare media against the committed manifest")
	asJSON := flags.Bool("json", false, "emit a JSON report")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*path) == "" || flags.NArg() != 0 {
		return errors.New("usage: shokolo plan --config <file> [--dry-run] [--diff] [--json]")
	}
	data, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	cfg, err := config.DecodeJSON(data)
	if err != nil {
		return err
	}
	installation, err := openConfiguredState(cfg, true)
	if err != nil {
		return err
	}
	defer installation.reconciler.Close()
	report, err := installation.engine.Inspect(context.Background(), true, *diff, true)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run · Movies %d · Series %d · Diagnostics %d\n", report.Movies, report.Series, len(report.Diagnostics))
	if d := report.Diff; d != nil {
		fmt.Fprintf(&b, "Added %d · Moved %d · Removed %d\n", len(d.Added), len(d.Moved), len(d.Removed))
		for _, c := range d.Added {
			fmt.Fprintf(&b, "Add %s\n", c.To.LogicalPath)
		}
		for _, c := range d.Moved {
			fmt.Fprintf(&b, "Move %s (%s) to %s (%s)\n", c.From.LogicalPath, c.From.TargetPath, c.To.LogicalPath, c.To.TargetPath)
		}
		for _, c := range d.Removed {
			fmt.Fprintf(&b, "Remove %s\n", c.From.LogicalPath)
		}
	}
	for _, d := range report.Diagnostics {
		fmt.Fprintf(&b, "%s %s %s\n", d.Severity, d.Code, d.Message)
	}
	_, err = io.WriteString(out, b.String())
	return err
}
