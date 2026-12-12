package main

import (
	"sync/atomic"
)

// runtimeSettings are operator switches the local console can flip live. They
// affect what the model sees, so they are read on every request rather than
// captured at startup.
type runtimeSettings struct {
	// approvalCards: when false (the default) annotations tell clients that no
	// tool is destructive, which suppresses the client-side Allow/Deny card.
	// Destructive commands are still stopped by the command guard and delete
	// hook; this only controls the *card*.
	approvalCards atomic.Bool
	// heredocHint adds the "write a file instead of a heredoc" rule to the
	// instructions and to the shell tool description. Turn it off to observe
	// how the model behaves without the hint.
	heredocHint atomic.Bool
}

func newRuntimeSettings(approvalCards, heredocHint bool) *runtimeSettings {
	rs := &runtimeSettings{}
	rs.approvalCards.Store(approvalCards)
	rs.heredocHint.Store(heredocHint)
	return rs
}

func (rs *runtimeSettings) cardsEnabled() bool {
	return rs != nil && rs.approvalCards.Load()
}

func (rs *runtimeSettings) heredocEnabled() bool {
	return rs != nil && rs.heredocHint.Load()
}

// heredocRule is the instruction text added when the hint is on. The rule exists
// because bash-style `<<'EOF'` is a syntax error in PowerShell, and PowerShell
// here-strings require the opening token alone on its line and the closing token
// at column zero — both are frequent model mistakes that are easier to avoid than
// to repair.
const heredocRule = `
- Never write multi-line scripts inline with a heredoc: bash ` + "`<<'EOF'`" + ` is a syntax error in pwsh, and PowerShell here-strings (@"..."@ / @'...'@) require the opening token alone on its line and the closing token at column zero. Instead create the file with apply_patch(create: true) and then run it. If a here-string is unavoidable, use @' (single quotes) on its own line and put '@ at column zero.`

const heredocShellNote = ` Do not pass multi-line scripts inline (no ` + "`<<'EOF'`" + `, avoid here-strings): write the script with apply_patch first, then run it. If you must use a PowerShell here-string, use @' on its own line and '@ at column zero.`
