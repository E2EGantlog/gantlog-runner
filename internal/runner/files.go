package runner

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// local revisa una ruta relativa que viene del servidor o de un zip: con barras «/», sin raíz, sin «..» que salga y
// sin unidad de Windows.
func local(rel string) (string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || strings.Contains(rel, `\`) ||
		(len(rel) >= 2 && rel[1] == ':') {
		return "", false
	}
	clean := path.Clean(rel)
	if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", false
	}
	return clean, true
}

// within une root con rel (ya revisada con local) y comprueba que ninguna carpeta del camino sea un enlace simbólico:
// así un enlace del repo no lleva la escritura fuera de root. El último elemento puede no existir.
func within(root, rel string) (string, error) {
	parts := strings.Split(rel, "/")
	cur := root
	for i, p := range parts {
		cur = filepath.Join(cur, p)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return filepath.Join(root, filepath.FromSlash(rel)), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink != 0 && i < len(parts)-1 {
			return "", fmt.Errorf("%s goes through a symbolic link", rel)
		}
	}
	return cur, nil
}

// fileEntry es un archivo para el zip: ruta relativa con «/» y ruta real.
type fileEntry struct {
	rel, abs string
	info     fs.FileInfo
}

// collect expande los patrones de artefactos dentro de dir: comodines por ruta, carpetas enteras y archivos sueltos.
// Ignora lo que sale de dir y los enlaces simbólicos.
func collect(dir string, patterns []string) ([]fileEntry, error) {
	seen := map[string]bool{}
	var out []fileEntry
	add := func(rel, abs string, info fs.FileInfo) {
		if !seen[rel] && info.Mode().IsRegular() {
			seen[rel] = true
			out = append(out, fileEntry{rel: rel, abs: abs, info: info})
		}
	}
	fsys := os.DirFS(dir)
	for _, p := range patterns {
		p = strings.TrimSuffix(p, "/")
		clean, ok := local(p)
		if p == "." {
			clean, ok = ".", true
		}
		if !ok {
			continue
		}
		matches, err := fs.Glob(fsys, clean)
		if err != nil {
			return nil, fmt.Errorf("bad artifact pattern %q: %w", p, err)
		}
		for _, m := range matches {
			abs, err := within(dir, m)
			if err != nil {
				continue
			}
			info, err := os.Lstat(abs)
			if err != nil || info.Mode()&fs.ModeSymlink != 0 {
				continue
			}
			if !info.IsDir() {
				add(m, abs, info)
				continue
			}
			err = filepath.WalkDir(abs, func(walked string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Type()&fs.ModeSymlink != 0 || d.IsDir() {
					return nil
				}
				info, err := d.Info()
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(dir, walked)
				if err != nil {
					return err
				}
				add(filepath.ToSlash(rel), walked, info)
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, nil
}

// writeZip escribe los archivos en w (zip con rutas relativas y «/»), conservando los permisos.
func writeZip(w io.Writer, files []fileEntry) error {
	zw := zip.NewWriter(w)
	for _, f := range files {
		h, err := zip.FileInfoHeader(f.info)
		if err != nil {
			return err
		}
		h.Name = f.rel
		h.Method = zip.Deflate
		dst, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		src, err := os.Open(f.abs)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		src.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

// unzip abre el zip en dir sin dejar que nada salga de dir: rechaza rutas absolutas o con «..», no crea enlaces
// simbólicos y corta si lo descomprimido pasa de limit bytes.
func unzip(zipPath, dir string, limit int64) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	var total int64
	for _, f := range zr.File {
		rel, ok := local(strings.TrimSuffix(f.Name, "/"))
		if !ok {
			return fmt.Errorf("artifact entry %q is outside the build folder", f.Name)
		}
		mode := f.Mode()
		if mode&fs.ModeSymlink != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			continue
		}
		dst, err := within(dir, rel)
		if err != nil {
			return err
		}
		if mode.IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := mkdirParents(dir, rel); err != nil {
			return err
		}
		// Un enlace simbólico que ya esté en ese lugar se quita: no se escribe a través de él.
		if info, err := os.Lstat(dst); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
		n, err := extract(f, dst, limit-total)
		total += n
		if err != nil {
			return err
		}
	}
	return nil
}

// mkdirParents crea las carpetas de rel dentro de root, revisando que ninguna sea un enlace simbólico.
func mkdirParents(root, rel string) error {
	parent := path.Dir(rel)
	if parent == "." {
		return nil
	}
	p, err := within(root, parent)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(p); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link", parent)
	}
	return os.MkdirAll(p, 0o755)
}

func extract(f *zip.File, dst string, budget int64) (int64, error) {
	src, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode().Perm()|0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(src, budget+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > budget {
		err = errors.New("artifacts are too large once extracted")
	}
	return n, err
}

// copyTree copia src (archivo o carpeta) a dst conservando permisos; se salta los enlaces simbólicos. dst ya fue
// revisado con within.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			if t, err := os.Lstat(target); err == nil && t.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s is a symbolic link", target)
			}
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if t, err := os.Lstat(target); err == nil && t.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(target); err != nil {
				return err
			}
		}
		return copyFile(p, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, perm|0o600)
}

// humanBytes muestra un tamaño legible (1.2 MB).
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
