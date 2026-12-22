package claudecode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cheetahbyte/soma/pkg/soma"
)

// blockGuess is how long an account is skipped when Claude Code gives no reset time.
const blockGuess = 15 * time.Minute

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Account is one Claude login. The default account has an empty Name.
type Account struct{ Name, Dir string }

func (a Account) label() string {
	if a.Name == "" {
		return "default"
	}
	return a.Name
}

func ValidAccountName(name string) bool {
	return name != "default" && accountName.MatchString(name)
}

// AccountDir is the CLAUDE_CONFIG_DIR of an additional account under a user root.
func AccountDir(root, name string) string { return filepath.Join(root, "claude-accounts", name) }

// Accounts returns the default account, then the named ones in order.
func Accounts(root, configDir string, names []string) ([]Account, error) {
	out := []Account{{Dir: configDir}}
	for i, name := range names {
		if !ValidAccountName(name) {
			return nil, fmt.Errorf("invalid Claude account name %q", name)
		}
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("Claude account %q is listed twice", name)
		}
		out = append(out, Account{Name: name, Dir: AccountDir(root, name)})
	}
	return out, nil
}

// LoggedIn drops additional accounts that have never been set up.
func LoggedIn(accounts []Account) []Account {
	var out []Account
	for _, a := range accounts {
		if a.Name != "" {
			if fi, err := os.Stat(a.Dir); err != nil || !fi.IsDir() {
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

type blockKey struct{ account, family string } // family "": every model

type block struct {
	until time.Time
	known bool // Claude Code reported the reset time
}

// limitFamily is the model family a limit is confined to, or "".
func limitFamily(s string) string {
	s = strings.ToLower(s)
	for _, f := range []string{"opus", "sonnet", "haiku", "fable"} {
		if strings.Contains(s, "seven_day_"+f) || strings.Contains(s, f+" limit") {
			return f
		}
	}
	return ""
}

func (p *Provider) block(pr *proc, text string) {
	b := block{until: time.Now().Add(blockGuess)}
	if d := pr.untilReset(); d > 0 {
		b = block{until: time.Now().Add(d), known: true}
	}
	source := pr.limitType
	if source == "" {
		source = text
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.blocks == nil {
		p.blocks = map[blockKey]block{}
	}
	p.blocks[blockKey{pr.account, limitFamily(source)}] = b
}

// blocked returns the limit that keeps the account from serving model.
func (p *Provider) blocked(account, model string) (block, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out block
	for key, b := range p.blocks {
		if !b.until.After(time.Now()) {
			delete(p.blocks, key)
			continue
		}
		if key.account == account && strings.Contains(strings.ToLower(model), key.family) && b.until.After(out.until) {
			out = b
		}
	}
	return out, !out.until.IsZero()
}

// choose keeps a conversation on its account while that account has quota,
// and otherwise takes the first that has. When none has, Claude Code is asked
// anyway, since a limit can lift before its reported reset.
func (p *Provider) choose(pl plan, model string) Account {
	accounts := LoggedIn(p.accounts)
	fallback := accounts[0]
	if pl.Resume != "" {
		if i := slices.IndexFunc(accounts, func(a Account) bool { return a.Name == pl.Base.Account }); i >= 0 {
			fallback = accounts[i]
			if _, no := p.blocked(fallback.Name, model); !no {
				return fallback
			}
		}
	}
	if a, ok := p.next(model, nil); ok {
		return a
	}
	return fallback
}

func (p *Provider) next(model string, tried map[string]bool) (Account, bool) {
	for _, a := range LoggedIn(p.accounts) {
		if _, no := p.blocked(a.Name, model); !no && !tried[a.Name] {
			return a, true
		}
	}
	return Account{}, false
}

// earliestReset lowers a quota error's RetryAfter to the first account's reset.
func (p *Provider) earliestReset(pe *soma.ProviderError, model string) {
	for _, a := range LoggedIn(p.accounts) {
		if b, no := p.blocked(a.Name, model); no && b.known {
			if d := time.Until(b.until); d > 0 && d < pe.RetryAfter {
				pe.RetryAfter = d
			}
		}
	}
}

func isQuota(err error) (*soma.ProviderError, bool) {
	var pe *soma.ProviderError
	return pe, errors.As(err, &pe) && pe.Kind == soma.ErrQuota
}
