package omniflux

import (
	"go/token"
	"net/http"
	"strings"
)

type target struct {
	routeHandler
	// Keep the captures and native endpoint in the route itself. A plain
	// route needs neither a closure nor a separately allocated slice header.
	endpointHandler
	native bool
}

// A service that leaves tracing to its caller can return this handler
// directly from NativeHandler without allocating a wrapper per lookup.
type routeHandler struct {
	pattern string
	handler http.Handler
}

func (h *routeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Pattern = h.pattern
	h.handler.ServeHTTP(w, r)
}

// Match without materializing captures. Only the selected endpoint pays
// for reading a path field, and failed branches have no state to undo.
type index struct {
	exactSizes, terminalSizes uint64
	exact                     map[string]*target
	terminal                  map[string]*target
	root                      *branch
}

type branch struct {
	literal   string
	single    *branch
	literals  map[string]*branch
	variable  *branch
	end, rest *target
}

func (i *index) add(path string, t *target) {
	fields := t.fields
	switch {
	case len(fields) == 0:
		if i.exact == nil {
			i.exact = make(map[string]*target)
		}
		i.exactSizes |= sizeBit(len(path))
		insert(i.exact, path, t)
	case len(fields) == 1 && !fields[0].rest && fields[0].last:
		if i.terminal == nil {
			i.terminal = make(map[string]*target)
		}
		i.terminalSizes |= sizeBit(fields[0].offset)
		insert(i.terminal, path[:fields[0].offset], t)
	default:
		if i.root == nil {
			i.root = &branch{}
		}
		b := i.root
		for part := range strings.SplitSeq(path[1:], "/") {
			switch {
			case strings.HasSuffix(part, "...}"):
				setTarget(&b.rest, t)
				return
			case strings.HasPrefix(part, "{"):
				if b.variable == nil {
					b.variable = &branch{}
				}
				b = b.variable
			default:
				b = b.literalChild(part)
			}
		}
		setTarget(&b.end, t)
	}
}

// A single fixed edge is common between two captures. Promote it to a
// dictionary only when another literal competes for the same segment.
func (b *branch) literalChild(part string) *branch {
	if b.literals == nil {
		if b.single == nil {
			b.literal = part
			b.single = &branch{}
		}
		if b.literal == part {
			return b.single
		}
		b.literals = map[string]*branch{b.literal: b.single}
		b.single = nil
	}
	child := b.literals[part]
	if child == nil {
		child = &branch{}
		b.literals[part] = child
	}
	return child
}

func insert(table map[string]*target, key string, t *target) {
	if old := table[key]; old != nil {
		conflict(old, t)
	}
	table[key] = t
}

func setTarget(slot **target, t *target) {
	if *slot != nil {
		conflict(*slot, t)
	}
	*slot = t
}

func conflict(old, t *target) {
	panic("omniflux: " + t.pattern + " conflicts with " + old.pattern)
}

// Reject impossible key lengths before hashing. Collisions modulo 64
// still go through the full map lookup and cannot change precedence.
func sizeBit(length int) uint64 { return 1 << uint(length&63) }

func (i *index) find(path string) *target {
	if i == nil { // No bindings for this method.
		return nil
	}
	if i.exactSizes&sizeBit(len(path)) != 0 {
		if t := i.exact[path]; t != nil {
			return t
		}
	}
	if i.terminal != nil {
		start := strings.LastIndexByte(path, '/') + 1
		if start < len(path) && i.terminalSizes&sizeBit(start) != 0 {
			if t := i.terminal[path[:start]]; t != nil {
				return t
			}
		}
	}
	if i.root == nil || !strings.HasPrefix(path, "/") {
		return nil
	}
	return i.root.find(path)
}

// A literal takes priority over a single segment, then a trailing wildcard.
func (b *branch) find(path string) *target {
	for path != "" {
		// Compare a single literal directly. There is no reason to search
		// the path for a separator when we know its exact position.
		if b.single != nil && b.variable == nil {
			n := len(b.literal) + 1
			if !strings.HasPrefix(path[1:], b.literal) || (len(path) > n && path[n] != '/') {
				return b.rest
			}
			if b.rest != nil {
				if hit := b.single.find(path[n:]); hit != nil {
					return hit
				}
				return b.rest
			}
			b, path = b.single, path[n:]
			continue
		}
		part, tail := path[1:], ""
		if end := strings.IndexByte(part, '/'); end >= 0 {
			part, tail = part[:end], part[end:]
		}
		var child *branch
		if b.single != nil {
			if b.literal == part {
				child = b.single
			}
		} else if b.literals != nil {
			child = b.literals[part]
		}
		if child != nil {
			if hit := child.find(tail); hit != nil {
				return hit
			}
		}
		if b.variable == nil || part == "" {
			return b.rest
		}
		if b.rest != nil {
			if hit := b.variable.find(tail); hit != nil {
				return hit
			}
			return b.rest
		}
		b, path = b.variable, tail
	}
	return b.end
}

// The first capture starts at a fixed byte offset. Other captures skip
// complete segments relative to that offset, regardless of their lengths.
type field struct {
	name         string
	offset, skip int
	last, rest   bool
}

func parseFields(path string) []field {
	first := strings.IndexAny(path, "{}:*")
	if first < 0 {
		return nil
	}
	var fields []field
	offset, skip := strings.LastIndexByte(path[:first], '/')+1, 0
	for remaining := path[offset:]; remaining != ""; {
		part, tail, more := strings.Cut(remaining, "/")
		remaining = tail
		if strings.ContainsAny(part, "{}") {
			inner, open := strings.CutPrefix(part, "{")
			inner, closeBrace := strings.CutSuffix(inner, "}")
			name, rest := strings.CutSuffix(inner, "...")
			if !open || !closeBrace || !token.IsIdentifier(name) || (rest && more) {
				panic("omniflux: invalid path field in " + path)
			}
			for _, f := range fields {
				if f.name == name {
					panic("omniflux: duplicate field " + name)
				}
			}
			fields = append(fields, field{name: name, offset: offset, skip: skip, last: !more, rest: rest})
		} else if strings.HasPrefix(part, ":") || strings.HasPrefix(part, "*") {
			panic("omniflux: use {name} or {name...} in " + path)
		}
		if len(fields) == 0 {
			offset += len(part) + 1
		} else {
			skip++
		}
	}
	return fields
}

func (f *field) read(path string) string {
	if f.offset > len(path) {
		return ""
	}
	value := path[f.offset:]
	if f.last {
		if f.skip == 0 {
			return value
		}
		if !f.rest {
			return value[strings.LastIndexByte(value, '/')+1:]
		}
	}
	for range f.skip {
		_, tail, ok := strings.Cut(value, "/")
		if !ok {
			return ""
		}
		value = tail
	}
	if f.last {
		return value
	}
	segment, _, _ := strings.Cut(value, "/")
	return segment
}
