package fbhttp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/filebrowser/filebrowser/v2/rules"
)

// SearchCacheKey identifies the authorization policy used by a search request.
// The search package uses it to keep cached result sets from being reused under
// a different user or rule configuration.
func (d *data) SearchCacheKey() string {
	h := sha256.New()
	fmt.Fprintf(h, "user=%d\nhide_dotfiles=%t\ncase_insensitive=%t\n",
		d.user.ID, d.user.HideDotfiles, d.server.CaseInsensitiveFs)
	writeRulesCacheKey(h, d.settings.Rules)
	writeRulesCacheKey(h, d.user.Rules)
	return hex.EncodeToString(h.Sum(nil))
}

func writeRulesCacheKey(h interface{ Write([]byte) (int, error) }, rules []rules.Rule) {
	for _, rule := range rules {
		regexpRaw := ""
		if rule.Regexp != nil {
			regexpRaw = rule.Regexp.Raw
		}
		fmt.Fprintf(h, "rule=%t allow=%t path=%s regexp=%t raw=%s\n",
			rule.Regex, rule.Allow, rule.Path, rule.Regexp != nil, regexpRaw)
	}
}
