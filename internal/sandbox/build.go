package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// maxBuildContext caps the size of a build context we are willing to send.
const maxBuildContext = 256 << 20

// ContextHash returns a stable hash of a build context directory (file paths,
// modes and contents), used for image tags like gauntlet/<season>:<hash>.
func ContextHash(dir string) (string, error) {
	files, err := contextFiles(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.rel))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%o\x00%d\x00", f.rel, f.mode.Perm(), len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

type ctxFile struct {
	rel  string
	mode fs.FileMode
}

// contextFiles lists regular files under dir, sorted, skipping .git. Symlinks
// are rejected so a build context cannot pull in files from outside.
func contextFiles(dir string) ([]ctxFile, error) {
	var out []ctxFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("build context %s contains a symlink: %s", dir, p)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out = append(out, ctxFile{rel: filepath.ToSlash(rel), mode: info.Mode()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, err
}

func tarContext(dir string) (*bytes.Buffer, error) {
	files, err := contextFiles(dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.rel))
		if err != nil {
			return nil, err
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.rel, Mode: int64(f.mode.Perm()), Size: int64(len(data))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
		if buf.Len() > maxBuildContext {
			return nil, fmt.Errorf("build context %s is larger than %d bytes", dir, maxBuildContext)
		}
	}
	return &buf, tw.Close()
}

// ImageExists reports whether an image tag is present locally.
func (d *Docker) ImageExists(ctx context.Context, tag string) (bool, error) {
	_, err := d.cli.ImageInspect(ctx, tag)
	if err == nil {
		return true, nil
	}
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect image %s: %w", tag, err)
}

// BuildImage builds dockerfile (relative to contextDir) and tags it. It is a
// no-op when the tag already exists. Build output goes to log (may be nil).
func (d *Docker) BuildImage(ctx context.Context, contextDir, dockerfile, tag string, log io.Writer) error {
	return d.BuildImageArgs(ctx, contextDir, dockerfile, tag, nil, log)
}

// BuildImageArgs is BuildImage with build arguments (for example the base
// image of a CLI-runtime layer).
func (d *Docker) BuildImageArgs(ctx context.Context, contextDir, dockerfile, tag string, args map[string]string, log io.Writer) error {
	if ok, err := d.ImageExists(ctx, tag); err != nil || ok {
		return err
	}
	if _, err := SafeJoin(contextDir, dockerfile); err != nil {
		return err
	}
	buf, err := tarContext(contextDir)
	if err != nil {
		return err
	}
	res, err := d.cli.ImageBuild(ctx, buf, client.ImageBuildOptions{
		Tags: []string{tag}, Dockerfile: filepath.ToSlash(dockerfile), Remove: true, ForceRemove: true, BuildArgs: buildArgs(args),
	})
	if err != nil {
		return fmt.Errorf("build image %s: %w", tag, err)
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	for {
		var msg struct {
			Stream string `json:"stream"`
			Error  string `json:"error"`
		}
		if err := dec.Decode(&msg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("build image %s: read output: %w", tag, err)
		}
		if msg.Error != "" {
			return fmt.Errorf("build image %s: %s", tag, strings.TrimSpace(msg.Error))
		}
		if log != nil && msg.Stream != "" {
			io.WriteString(log, msg.Stream) //nolint:errcheck // log is best effort
		}
	}
	if ok, err := d.ImageExists(ctx, tag); err != nil || !ok {
		return fmt.Errorf("build image %s: image missing after build (%v)", tag, err)
	}
	return nil
}

func buildArgs(args map[string]string) map[string]*string {
	if len(args) == 0 {
		return nil
	}
	out := make(map[string]*string, len(args))
	for k, v := range args {
		out[k] = &v
	}
	return out
}
