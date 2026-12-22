package rooms

import (
	"slices"
	"strings"
)

// AddressIn is Address's choice of recipients among members, the room's
// members now, with handle naming each (Handle): the one rule both the
// rooms table and the broker's standing rooms apply. The caller has
// already decided that sender may post in the room.
func AddressIn(sender Party, members []Party, handle func(Party) string, names []string, first string) Addressing {
	sender = norm(sender)
	byHandle := map[string]Party{}
	ambiguous := map[string]bool{}
	for _, m := range members {
		h := handle(m)
		if m == sender || h == "" {
			continue
		}
		if _, dup := byHandle[h]; dup {
			ambiguous[h] = true
		}
		byHandle[h] = m
	}
	resolve := func(name string) (Party, bool) {
		h := strings.ToLower(name)
		p, ok := byHandle[h]
		return p, ok && !ambiguous[h]
	}
	var a Addressing
	for _, n := range names {
		p, ok := resolve(n)
		switch {
		case !ok:
			if !slices.ContainsFunc(a.Unresolved, func(u string) bool { return strings.EqualFold(u, n) }) {
				a.Unresolved = append(a.Unresolved, n)
			}
		case !slices.Contains(a.To, p):
			a.To = append(a.To, p)
		}
	}
	// first resolves only if it is also one of names. A raw token from a
	// refused candidate is one of names only when the same name appears
	// later in the text as a valid mention ("‍@a hi @a" names a);
	// otherwise it is unknown even when it spells a member's handle.
	if first != "" && !strings.EqualFold(first, handle(sender)) {
		_, ok := resolve(first)
		if !ok || !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, first) }) {
			a.UnknownFirst = first
		}
	}
	from := a.To
	if len(a.To) == 0 || a.UnknownFirst != "" {
		from = members
	}
	for _, p := range from {
		if p.Kind == KindAgent && p != sender {
			a.Deliver = append(a.Deliver, p)
		}
	}
	return a
}
