package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Where a plugin comes from: a folder, or the releases of a GitHub repo.
type pluginSource struct {
	text string // as saved in state.json, without the tag
	dir  string // a folder, or ""
	repo string // ORG/REPO, or ""
	tag  string // a release the user asked for, or "" for the latest
}

const officialPlugins = "github.com/phuzle/alm-"

var pluginRepoRe = regexp.MustCompile(`^(?:https://)?github\.com/([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+?)(?:\.git)?/?(?:@([A-Za-z0-9][A-Za-z0-9._+-]*))?$`)

// parsePluginSource reads NAME, github.com/ORG/REPO (both with an optional
// @TAG) or a folder, which has to look like a path (./demo).
func parsePluginSource(s string) (pluginSource, error) {
	if name, _, _ := strings.Cut(s, "@"); pluginNameRe.MatchString(name) {
		s = officialPlugins + s
	}
	if m := pluginRepoRe.FindStringSubmatch(s); m != nil {
		return pluginSource{text: "github.com/" + m[1], repo: m[1], tag: m[2]}, nil
	}
	if fi, err := os.Stat(s); err == nil && fi.IsDir() {
		abs, err := filepath.Abs(s)
		return pluginSource{text: abs, dir: abs}, err
	}
	return pluginSource{}, fmt.Errorf("%q isn't a plugin name, a github.com/ORG/REPO address or a folder", s)
}

func (s pluginSource) official() bool { return strings.HasPrefix(s.text, officialPlugins) }

// stagedPlugin is a plugin fetched and checked, but not installed yet.
type stagedPlugin struct {
	pluginManifest
	src        pluginSource
	tag        string
	dir        string // a temporary folder, or the author's when linked
	id         string // folder name under versions/
	linked     bool
	dependency bool
	neededBy   string
}

const maxPluginSize = 512 << 20

// stagePlugin fetches a plugin into a new folder under tmp and checks it.
// Nothing in it is run.
func stagePlugin(src pluginSource, tmp string, link bool) (*stagedPlugin, error) {
	st := &stagedPlugin{src: src, linked: link}
	if link {
		if src.dir == "" {
			return nil, errors.New("--link needs a folder")
		}
		st.dir = src.dir
	} else {
		d, err := os.MkdirTemp(tmp, "p")
		if err != nil {
			return nil, err
		}
		st.dir = d
		if src.dir != "" {
			err = copyPluginDir(src.dir, d)
		} else {
			st.tag, err = fetchRelease(src, d)
		}
		if err != nil {
			return nil, err
		}
	}
	m, err := readManifest(st.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s has no plugin.json", src.text)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src.text, err)
	}
	st.pluginManifest = m
	if why := m.incompatible(); why != "" {
		return nil, fmt.Errorf("%s %s: %s", m.Name, m.Version, why)
	}
	exe := pluginExe(st.dir, m.Name)
	fi, err := os.Stat(exe)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s has no program named %s", src.text, filepath.Base(exe))
	}
	if runtime.GOOS != "windows" && fi.Mode()&0o111 == 0 {
		return nil, fmt.Errorf("%s isn't executable (chmod +x it)", filepath.Base(exe))
	}
	if !link {
		sum, err := hashDir(st.dir)
		if err != nil {
			return nil, err
		}
		st.id = strings.TrimPrefix(m.Version, "v") + "-" + sum[:12]
	}
	return st, nil
}

// hashDir identifies a folder by its file names and contents.
func hashDir(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		one := sha256.New()
		if _, err := io.Copy(one, f); err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%x\n", filepath.ToSlash(rel), one.Sum(nil))
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func copyPluginDir(from, to string) error {
	left := int64(maxPluginSize)
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a plain file (use --link to run the plugin from its own folder)", p)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		return writePluginFile(to, rel, f, fi.Mode(), &left)
	})
}

// writePluginFile saves one file of a plugin inside dir, and nowhere else.
func writePluginFile(dir, name string, r io.Reader, mode fs.FileMode, left *int64) error {
	name = filepath.FromSlash(name)
	if !filepath.IsLocal(name) {
		return fmt.Errorf("the plugin has a file outside its folder: %q", name)
	}
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644|mode&0o111)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, *left+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if *left -= n; *left < 0 {
		return fmt.Errorf("the plugin is larger than %d MB", maxPluginSize>>20)
	}
	return err
}

// ---------------------------------------------------------- GitHub releases --

// pluginsURL is where releases are; tests point it at a server of their own.
func pluginsURL() string {
	if u := os.Getenv("ALM_PLUGINS_URL"); u != "" {
		return strings.TrimSuffix(u, "/")
	}
	return "https://github.com"
}

// latestTag asks GitHub where /releases/latest leads. Unlike its API, that
// has no hourly limit.
func latestTag(repo string) (string, error) {
	cl := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u := pluginsURL() + "/" + repo + "/releases/latest"
	for range 5 { // a renamed repo redirects first
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "alm/"+getVersion())
		resp, err := cl.Do(req)
		if err != nil {
			return "", err
		}
		resp.Body.Close()
		loc, err := resp.Location()
		if err != nil {
			return "", fmt.Errorf("github.com/%s doesn't exist or isn't public (%s)", repo, resp.Status)
		}
		if _, tag, ok := strings.Cut(loc.Path, "/releases/tag/"); ok {
			return tag, nil
		}
		if strings.HasSuffix(loc.Path, "/releases") {
			return "", fmt.Errorf("github.com/%s has no release yet", repo)
		}
		u = loc.String()
	}
	return "", fmt.Errorf("github.com/%s: too many redirects", repo)
}

// fetchRelease downloads REPO_OS_ARCH.tar.gz (or .zip) from a release, checks
// it against the release's checksums.txt and unpacks it into dir.
func fetchRelease(src pluginSource, dir string) (tag string, err error) {
	tag = src.tag
	if tag == "" {
		if tag, err = latestTag(src.repo); err != nil {
			return "", err
		}
	}
	base := pluginsURL() + "/" + src.repo + "/releases/download/" + url.PathEscape(tag) + "/"
	sums, err := download(base+"checksums.txt", 1<<20)
	if err != nil {
		return "", fmt.Errorf("%s %s: its checksums.txt: %w", src.text, tag, err)
	}
	_, repo, _ := strings.Cut(src.repo, "/")
	stem := repo + "_" + runtime.GOOS + "_" + runtime.GOARCH
	want, asset := "", ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		if n := strings.TrimPrefix(f[1], "*"); n == stem+".tar.gz" || n == stem+".zip" {
			want, asset = strings.ToLower(f[0]), n
		}
	}
	if asset == "" {
		return "", fmt.Errorf("%s %s has no build for %s/%s", src.text, tag, runtime.GOOS, runtime.GOARCH)
	}
	b, err := download(base+asset, maxPluginSize)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", src.text, tag, err)
	}
	if got := sha256.Sum256(b); hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("%s doesn't match its checksum; not installed", asset)
	}
	if strings.HasSuffix(asset, ".zip") {
		return tag, unzipPlugin(b, dir)
	}
	return tag, untarPlugin(b, dir)
}

func download(u string, limit int64) ([]byte, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "alm/"+getVersion())
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is too large", u)
	}
	return b, err
}

func untarPlugin(b []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	left := int64(maxPluginSize)
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeXGlobalHeader:
		case tar.TypeReg:
			if err := writePluginFile(dir, h.Name, tr, h.FileInfo().Mode(), &left); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the plugin's archive has a link or special file: %q", h.Name)
		}
	}
}

func unzipPlugin(b []byte, dir string) error {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return err
	}
	left := int64(maxPluginSize)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("the plugin's archive has a link or special file: %q", f.Name)
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		err = writePluginFile(dir, f.Name, r, f.Mode(), &left)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
