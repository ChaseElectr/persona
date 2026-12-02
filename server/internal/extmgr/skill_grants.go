package extmgr

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/extension"
)

// Granted skills (#16265, docs/assistant/office.md "From the office extension"): the host's own table
// (assistantskills.SkillGrant) names the one extension whose skill may take a built-in skill's place, and the programs
// of it that run without asking. The manager grants it only to that extension's package from the official market
// (officialPackage: installed from the official market, verified with the official signing key or a retired one; never
// `extension dev`, a local upload or a private market's package), and the node takes the grant only for what its own
// table names. Every other skill of that name (another extension's, a data skill, a package skill without the named
// programs) is left out, so the name stays the built-in's.

// skillGranted says, for skill s of p named name on the computers, whether the name is one the host grants (reserved)
// and whether this skill is granted it. specOf is the markets' spec by id (marketSpec), asked only for a reserved name.
func skillGranted(p *extension.Extension, s extension.SkillItem, name string, specOf func(id string) (string, bool)) (reserved, granted bool) {
	skill, ext, programs, ok := assistantskills.SkillGrant(name)
	if !ok {
		return false, false
	}
	if name != skill || p.Record.ID != ext || s.Dir == "" || s.FromData() {
		return true, false
	}
	for _, prog := range programs {
		if _, ok := s.Programs[prog]; !ok {
			return true, false
		}
	}
	return true, officialPackage(p.Record, specOf)
}

// marketSpecOf is the markets' spec by id as skillGranted asks it: none without a manager (tests).
func (ps *extensions) marketSpecOf() func(id string) (string, bool) {
	if ps == nil || ps.h == nil {
		return func(string) (string, bool) { return "", false }
	}
	return ps.h.marketSpec
}

// reservedSkillLog logs once, while it lasts, that a skill of a reserved name was left out.
func (ps *extensions) reservedSkillLog(extensionID, name, where string) {
	ps.dataLog("grants/"+extensionID+"/"+name+"/"+where, fmt.Sprintf("plugin %s: skill %s: not sent to %s, the name is Persona's built-in skill's and only the official package granted it may take it", extensionID, name, where))
}
