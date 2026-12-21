package runner

import (
	"fmt"
	"strings"
)

// shellScript arma el script POSIX de un trabajo: cada orden se muestra («$ orden») y corre; la primera que falla
// corta el trabajo con su código de salida.
func shellScript(lines []string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	for _, line := range lines {
		fmt.Fprintf(&b, "printf '\\033[32m$ %%s\\033[0m\\n' %s\n", shQuote(firstLine(line)))
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// powershellScript hace lo mismo en PowerShell (ejecutor shell en Windows).
func powershellScript(lines []string) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	for _, line := range lines {
		fmt.Fprintf(&b, "Write-Host ('$ ' + %s)\n", psQuote(firstLine(line)))
		b.WriteString(line)
		b.WriteString("\nif ($LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit $LASTEXITCODE }\n")
	}
	return b.String()
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
