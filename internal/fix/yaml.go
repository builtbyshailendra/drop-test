package fix

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/builtbyshailendra/drop-test/internal/kube"
)

// The names that come first, so that a patch reads like files that people write.
var first = []string{"name", "type", "strategy", "template", "spec", "terminationGracePeriodSeconds", "containers", "readinessProbe", "httpGet", "path", "port"}

// YAML writes a patch the way people write it. It knows maps, lists, text, numbers, yes, no and nothing.
func YAML(o kube.Object) string {
	b, _ := json.Marshal(o) // so that there's one kind of number
	var v any
	json.Unmarshal(b, &v)
	var out strings.Builder
	block(&out, v, 0, false)
	return out.String()
}

func block(out *strings.Builder, v any, depth int, inList bool) {
	pad := strings.Repeat("  ", depth)
	switch x := v.(type) {
	case map[string]any:
		keys := []string{}
		for k := range x {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int {
			i, j := slices.Index(first, a), slices.Index(first, b)
			if i >= 0 && j >= 0 {
				return i - j
			}
			if (i >= 0) != (j >= 0) {
				return j - i // the known one is not -1
			}
			return strings.Compare(a, b)
		})
		for i, k := range keys {
			if i > 0 || !inList {
				out.WriteString(pad)
			}
			out.WriteString(k + ":")
			nested(out, x[k], depth)
		}
	case []any:
		for _, e := range x {
			out.WriteString(pad + "- ")
			if _, isMap := e.(map[string]any); isMap {
				block(out, e, depth+1, true)
			} else {
				out.WriteString(scalar(e) + "\n")
			}
		}
	}
}

func nested(out *strings.Builder, v any, depth int) {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			out.WriteString(" {}\n")
			return
		}
		out.WriteString("\n")
		block(out, x, depth+1, false)
	case []any:
		out.WriteString("\n")
		block(out, x, depth+1, false)
	default:
		out.WriteString(" " + scalar(v) + "\n")
	}
}

func scalar(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		plain := x != "" && !strings.ContainsAny(x, ":#{}[],&*!|>'\"%@` \t\n") && !strings.HasPrefix(x, "-")
		var n json.Number
		if plain && json.Unmarshal([]byte(x), &n) != nil && x != "true" && x != "false" && x != "null" && x != "yes" && x != "no" {
			return x
		}
		b, _ := json.Marshal(x)
		return string(b)
	}
	b, _ := json.Marshal(v)
	return fmt.Sprint(string(b))
}
