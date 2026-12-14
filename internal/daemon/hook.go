package daemon

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/engine"
)

// HookScript is what `portal hook <shell>` prints for the shell's rc file.
// On every directory change it runs `portal hook check`, which asks the
// daemon (never the relay) and prints at most a few lines, only when the
// checkout needs attention. With no daemon it prints nothing.
func HookScript(shell string) (string, error) {
	switch shell {
	case "zsh":
		return `_portal_hook() {
  [[ "$PWD" == "$_PORTAL_LAST_DIR" ]] && return
  _PORTAL_LAST_DIR="$PWD"
  command portal hook check 2>/dev/null
}
autoload -Uz add-zsh-hook
add-zsh-hook precmd _portal_hook
`, nil
	case "bash":
		return `_portal_hook() {
  [ "$PWD" = "$_PORTAL_LAST_DIR" ] && return
  _PORTAL_LAST_DIR="$PWD"
  command portal hook check 2>/dev/null
}
case ";${PROMPT_COMMAND:-};" in
  *";_portal_hook;"*) ;;
  *) PROMPT_COMMAND="_portal_hook${PROMPT_COMMAND:+;$PROMPT_COMMAND}" ;;
esac
`, nil
	case "fish":
		return `function _portal_hook --on-variable PWD
  command portal hook check 2>/dev/null
end
_portal_hook
`, nil
	}
	return "", fmt.Errorf("unsupported shell %q (zsh, bash or fish)", shell)
}

// envNoticeFor is how long the shell hook says a checkout switched
// environment.
const envNoticeFor = 2 * time.Minute

// Attention lists what needs doing in the checkout containing dir, one line
// each. Empty when all is well or dir is not a known checkout.
func Attention(st Status, dir string) []string {
	var co *Checkout
	for i := range st.Checkouts {
		c := &st.Checkouts[i]
		if (dir == c.Root || strings.HasPrefix(dir, c.Root+string(filepath.Separator))) && (co == nil || len(c.Root) > len(co.Root)) {
			co = c
		}
	}
	if co == nil {
		return nil
	}
	var out []string
	for _, w := range co.Warnings {
		out = append(out, "portal: WARNING: "+w)
	}
	if co.Error != "" {
		out = append(out, "portal: sync failed: "+co.Error)
	}
	switch {
	case co.EnvHeld != "" && !strings.HasPrefix(co.EnvHeld, "switching"):
		out = append(out, "portal: "+co.EnvHeld)
	case !co.EnvSwitched.IsZero() && time.Since(co.EnvSwitched) < envNoticeFor:
		out = append(out, fmt.Sprintf("portal: this checkout now has %s values (%s): restart anything that read them before", co.Env, co.EnvWhy))
	}
	if co.EnvWanted != "" {
		out = append(out, fmt.Sprintf("portal: %s → %s, which isn't on this machine: %s values here", co.EnvWhy, co.EnvWanted, co.Env))
	}
	for _, c := range co.Clashes {
		name := c.Key
		if name == "" {
			name = c.Path
		}
		if c.Machine == "" {
			out = append(out, fmt.Sprintf("portal: %s changed %s for the team; yours isn't shared → portal share --mine %s, or --theirs %s", c.By, name, name, name))
		} else {
			out = append(out, fmt.Sprintf("portal: %s changed %s for the team; this machine keeps its own → portal unkeep %s drops yours, portal keep %s keeps it", c.By, name, name, name))
		}
	}
	for _, f := range co.Files {
		switch f.State {
		case engine.Conflict:
			keys := strings.Join(f.Keys, ", ")
			if keys == "" {
				keys = "whole file"
			}
			if f.Held {
				out = append(out, fmt.Sprintf("portal: %s changed on both sides (%s): kept this machine's value, the rest syncs → portal resolve %s", f.Path, keys, f.Path))
			} else {
				out = append(out, fmt.Sprintf("portal: %s has a conflict (%s) → portal resolve %s", f.Path, keys, f.Path))
			}
		case engine.New:
			if st.Mode != engine.ModeInject {
				out = append(out, fmt.Sprintf("portal: %s is on Portal but not here (not in .gitignore) → portal pull", f.Path))
			}
		}
	}
	return out
}
