// Package mask tapa los secretos en el log antes de mandarlo a Gantlog. El servidor también enmascara, pero el runner
// lo hace primero para que un secreto nunca salga de la máquina. Trabaja por líneas completas: un secreto partido
// entre dos envíos no se escapa, porque solo se manda una línea cuando terminó (o al final del trabajo).
package mask

import (
	"sort"
	"strings"
)

// Masker reemplaza cada secreto por [MASKED].
type Masker struct {
	replacer *strings.Replacer
}

// New arma el reemplazo; los secretos más largos primero (si uno contiene a otro, se tapa entero).
func New(secrets []string) *Masker {
	list := []string{}
	seen := map[string]bool{}
	for _, s := range secrets {
		if len(s) >= 4 && !seen[s] {
			seen[s] = true
			list = append(list, s)
		}
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	pairs := make([]string, 0, len(list)*2)
	for _, s := range list {
		pairs = append(pairs, s, "[MASKED]")
	}
	return &Masker{replacer: strings.NewReplacer(pairs...)}
}

// Mask tapa los secretos del texto.
func (m *Masker) Mask(text string) string {
	if m == nil || m.replacer == nil {
		return text
	}
	return m.replacer.Replace(text)
}
