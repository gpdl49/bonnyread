package node

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// KnownTools are the native tools a node detects and advertises (ARC-054).
var KnownTools = []string{"alass", "ffmpeg", "ffprobe", "ffsubsync", "fpcalc"}

// versionArgs are the arguments that print each tool's version.
var versionArgs = map[string][]string{
	"alass":     {"--version"},
	"ffmpeg":    {"-version"},
	"ffprobe":   {"-version"},
	"ffsubsync": {"--version"},
	"fpcalc":    {"-version"},
}

var versionPattern = regexp.MustCompile(`\d+(?:\.\d+)+(?:[-+.~][0-9A-Za-z.]+)?|\bn\d[0-9A-Za-z.-]*`)

// LookPath and Output are replaced by tests.
var (
	LookPath = exec.LookPath
	Output   = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, path, args...).CombinedOutput()
	}
)

// DetectTools finds the known tools on PATH and their versions. A tool that
// is present but whose version cannot be read is advertised as "unknown".
func DetectTools(ctx context.Context) map[string]string {
	tools := map[string]string{}
	for _, name := range KnownTools {
		path, err := LookPath(name)
		if err != nil {
			continue
		}
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, err := Output(call, path, versionArgs[name]...)
		cancel()
		version := "unknown"
		if err == nil {
			firstLine, _, _ := strings.Cut(string(out), "\n")
			if match := versionPattern.FindString(firstLine); match != "" {
				version = match
			}
		}
		tools[name] = version
	}
	return tools
}

// Capability queues route jobs that need native tools to nodes that have
// them (PLT-034, ARC-054). A queue named tool_<a>_<b> holds jobs that need
// every listed tool; a node subscribes only to queues it satisfies, so River
// never hands it a job it cannot run. River queue names allow only
// lowercase letters and digits separated by single underscores or hyphens.
const toolQueuePrefix = "tool_"

// nodeQueuePrefix names a node-affine queue (PLT-054).
const nodeQueuePrefix = "node_"

// ToolQueue returns the queue for jobs that need tools, or base when none.
func ToolQueue(base string, tools ...string) string {
	if len(tools) == 0 {
		return base
	}
	sorted := slices.Clone(tools)
	slices.Sort(sorted)
	return toolQueuePrefix + strings.Join(slices.Compact(sorted), "_")
}

// QueueTools returns the tools a queue requires; ok is false for queues
// that are not capability queues.
func QueueTools(queue string) ([]string, bool) {
	rest, ok := strings.CutPrefix(queue, toolQueuePrefix)
	if !ok || rest == "" {
		return nil, false
	}
	return strings.Split(rest, "_"), true
}

// NodeQueue is the node-affine queue of a node: the ID lowercased, with
// other characters replaced by hyphens, and a hash suffix when the result
// would be ambiguous or longer than River's 64-character limit.
func NodeQueue(id string) string {
	var b strings.Builder
	dash := true
	for _, r := range strings.ToLower(id) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	name := strings.TrimSuffix(b.String(), "-")
	if name == strings.ToLower(id) && len(nodeQueuePrefix)+len(name) <= 64 {
		return nodeQueuePrefix + name
	}
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(id))
	suffix := fmt.Sprintf("%08x", sum.Sum32())
	if name != "" {
		suffix = "-" + suffix
	}
	if limit := 64 - len(nodeQueuePrefix) - len(suffix); len(name) > limit {
		name = strings.TrimSuffix(name[:limit], "-")
	}
	return nodeQueuePrefix + name + suffix
}

// Missing returns the required tools absent from advertised.
func Missing(advertised map[string]string, required []string) []string {
	var missing []string
	for _, tool := range required {
		if _, ok := advertised[tool]; !ok {
			missing = append(missing, tool)
		}
	}
	return missing
}

// EligibleQueues returns the capability queues, out of those that kinds
// use, that a node with these tools can serve.
func EligibleQueues(advertised map[string]string, queues []string) []string {
	var eligible []string
	for _, queue := range queues {
		if tools, ok := QueueTools(queue); ok && len(Missing(advertised, tools)) == 0 && !slices.Contains(eligible, queue) {
			eligible = append(eligible, queue)
		}
	}
	slices.Sort(eligible)
	return eligible
}

// ErrRouting reports that a job reached a node that cannot run it.
var ErrRouting = errors.New("job routed to an ineligible node")

// CheckRouting is the worker's routing contract (PLT-034): call it before
// side effects. It fails when this node lacks a tool the job needs or when
// a node-affine job reached another node.
func CheckRouting(self string, advertised map[string]string, required []string, affinity string) error {
	if affinity != "" && affinity != self {
		return fmt.Errorf("%w: job is pinned to node %s", ErrRouting, affinity)
	}
	if missing := Missing(advertised, required); len(missing) > 0 {
		return fmt.Errorf("%w: missing %s", ErrRouting, strings.Join(missing, ", "))
	}
	return nil
}
