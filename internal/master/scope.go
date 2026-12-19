package master

import (
	"time"

	"dux/internal/domain/access"
)

// idcScope is the set of IDCs a subject may list for an action. It mirrors
// policy target evaluation: grants restricted to a project or specific target
// do not grant listing visibility over infrastructure objects.
type idcScope struct {
	unrestricted bool
	allowed      map[string]bool
	ids          []string
}

func (s idcScope) allows(idcID string) bool {
	if s.unrestricted {
		return true
	}
	return s.allowed[idcID]
}

func computeIDCScope(subject access.Subject, action string, now time.Time) idcScope {
	vis := access.VisibilityFor(subject, action, now)
	if vis.Unrestricted {
		return idcScope{unrestricted: true}
	}
	scope := idcScope{allowed: map[string]bool{}}
	for _, cl := range vis.Clauses {
		if cl.ProjectID != "" || cl.TargetID != "" {
			// Project-only or target-only grants do not reveal shared infra.
			continue
		}
		if cl.IDC == "" || cl.IDC == "*" {
			return idcScope{unrestricted: true}
		}
		if !scope.allowed[cl.IDC] {
			scope.allowed[cl.IDC] = true
			scope.ids = append(scope.ids, cl.IDC)
		}
	}
	return scope
}
