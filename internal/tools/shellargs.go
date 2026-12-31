package tools

// Arguments of the shell tools. Weak models send numbers and booleans as
// strings, use names from other harnesses and invent parameters; a silently
// ignored one (run_in_background) turns a background timer into a foreground
// command that gets killed. So: convert what is unambiguous, refuse the rest
// with the exact names to use.

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// argSpec is one accepted parameter of a shell tool.
type argSpec struct {
	name string
	kind string // "string", "integer" or "boolean"
}

// shellAliases are names other harnesses use for ours.
var shellAliases = map[string]string{"run_in_background": "background"}

// decodeShellArgs validates and normalizes raw against params and decodes the
// result into out.
func decodeShellArgs(tool string, params []argSpec, raw json.RawMessage, out any) error {
	got := map[string]any{}
	if t := strings.TrimSpace(string(raw)); t != "" && t != "null" {
		if err := json.Unmarshal(raw, &got); err != nil {
			return fmt.Errorf("invalid input: %w", err)
		}
	}
	sent := make([]string, 0, len(got))
	for k := range got {
		sent = append(sent, k)
	}
	sort.Strings(sent)

	accepted := map[string]string{}
	names := make([]string, len(params))
	for i, p := range params {
		accepted[p.name], names[i] = p.kind, p.name
	}
	for alias, name := range shellAliases {
		v, ok := got[alias]
		if _, has := accepted[name]; !ok || !has {
			continue
		}
		delete(got, alias)
		if got[name] == nil {
			got[name] = v
		}
	}
	var unknown []string
	for k := range got {
		if _, ok := accepted[k]; !ok {
			unknown = append(unknown, strconv.Quote(k))
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("%s does not accept %s. You sent: %s. Use exactly these names: %s. Call %s again with them.",
			tool, strings.Join(unknown, ", "), strings.Join(sent, ", "), strings.Join(names, ", "), tool)
	}
	for _, p := range params {
		v, ok := got[p.name]
		if !ok {
			continue
		}
		s, isString := v.(string)
		s = strings.TrimSpace(s)
		if v == nil || (isString && s == "" && p.kind != "string") {
			delete(got, p.name)
			continue
		}
		switch p.kind {
		case "integer":
			f, isNumber := v.(float64)
			if isString {
				var err error
				f, err = strconv.ParseFloat(s, 64)
				isNumber = err == nil
			}
			if !isNumber || math.IsNaN(f) || math.Abs(f) > 1e15 {
				return fmt.Errorf("%s: %q must be a number, got %v", tool, p.name, v)
			}
			got[p.name] = int64(math.Round(f))
		case "boolean":
			switch b := v.(type) {
			case bool:
			case float64:
				if b != 0 && b != 1 {
					return fmt.Errorf("%s: %q must be true or false, got %v", tool, p.name, v)
				}
				got[p.name] = b == 1
			default:
				parsed, err := strconv.ParseBool(strings.ToLower(s))
				if !isString || err != nil {
					return fmt.Errorf("%s: %q must be true or false, got %v", tool, p.name, v)
				}
				got[p.name] = parsed
			}
		}
	}
	b, err := json.Marshal(got)
	if err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}
