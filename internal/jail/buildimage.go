package jail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/imagebuild"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// BuildSpec is one image build in the jail.
type BuildSpec struct {
	Ref           string            // the name the image is built under
	Base          string            // passed as the BASE build argument
	Dir           string            // the context on the host
	Containerfile string            // a file of the context
	Args          map[string]string // the recipe's build arguments
	// Digest is the context's digest the image's name was made from: a context
	// that is another by the time it is packed is refused, not built under
	// that name. "" does not check (tests).
	Digest string
}

// buildDirRE is the directory mktemp makes for a build's context in the jail.
var buildDirRE = regexp.MustCompile(`^/var/tmp/lever-build\.[A-Za-z0-9]{6,12}$`)

// builtRefRE is a name Lever gives a built image (imagebuild.Ref).
var builtRefRE = regexp.MustCompile(`^lever\.local/build-[a-z0-9][a-z0-9-]{0,62}:[0-9a-f]{16}$`)

func inJail(prefix []string, uid string, argv ...string) []string {
	return slices.Concat(prefix, []string{"env", "XDG_RUNTIME_DIR=/run/user/" + uid}, argv)
}

// BuildImage sends the context to the jail as a tar and builds spec.Ref with
// the jail's rootless podman, as the agents' own user: a fresh temporary
// directory receives the tar, `podman build` reads it with --pull=never (the
// only base is the one Lever loaded) and the build arguments as separate
// argv words, and the directory is removed at the end whatever happened. No
// credential and no part of the broker is passed. It returns the build's
// output, also when it fails.
func BuildImage(ctx context.Context, r proc.Runner, prefix []string, uid string, spec BuildSpec) (string, error) {
	if !builtRefRE.MatchString(spec.Ref) {
		return "", fmt.Errorf("build image: %q is not a name Lever gives a built image", spec.Ref)
	}
	if err := imagebuild.CheckArgs(spec.Args); err != nil {
		return "", fmt.Errorf("build image: %w", err)
	}
	if !imageRefOK(spec.Base) {
		return "", fmt.Errorf("build image: the base image %q is not an image name", spec.Base)
	}
	if strings.HasPrefix(spec.Containerfile, "/") || strings.Contains(spec.Containerfile, "..") || strings.ContainsAny(spec.Containerfile, "\x00\n") {
		return "", fmt.Errorf("build image: the Containerfile name %q is not plain", spec.Containerfile)
	}
	mk := slices.Concat(prefix, []string{"mktemp", "-d", "/var/tmp/lever-build.XXXXXXXX"})
	res, err := r.Run(ctx, nil, mk[0], mk[1:]...)
	if err != nil {
		return "", fmt.Errorf("build image: making a directory in the jail: %w: %s", err, podmanFailure(res.Stderr, res.Stdout))
	}
	dir := strings.TrimSpace(res.Stdout)
	if !buildDirRE.MatchString(dir) {
		return "", fmt.Errorf("build image: the jail made no usable directory")
	}
	defer func() {
		rm := slices.Concat(prefix, []string{"rm", "-rf", "--", dir})
		_, _ = r.Run(context.WithoutCancel(ctx), nil, rm[0], rm[1:]...)
	}()
	if err := sendContext(ctx, r, prefix, spec.Dir, dir, spec.Digest); err != nil {
		return "", err
	}
	argv := []string{"podman", "build", "--pull=never", "--build-arg", imagebuild.BaseArg + "=" + spec.Base}
	keys := make([]string, 0, len(spec.Args))
	for k := range spec.Args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		argv = append(argv, "--build-arg", k+"="+spec.Args[k])
	}
	argv = append(argv, "-t", spec.Ref, "-f", dir+"/"+spec.Containerfile, dir)
	b := inJail(prefix, uid, argv...)
	res, err = r.Run(ctx, nil, b[0], b[1:]...)
	out := res.Stdout
	if res.Stderr != "" {
		out += "\n" + res.Stderr
	}
	if err != nil {
		return out, fmt.Errorf("podman build: %w: %s", err, podmanFailure(res.Stderr, res.Stdout))
	}
	return out, nil
}

// imageRefOK is a conservative check of an image name passed as an argument.
var imageRefRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,511}$`)

func imageRefOK(s string) bool { return imageRefRE.MatchString(s) }

// sendContext packs the host directory src and unpacks it in the jail's dir.
func sendContext(ctx context.Context, r proc.Runner, prefix []string, src, dir, want string) error {
	pr, pw := io.Pipe()
	h := sha256.New()
	packErr := make(chan error, 1)
	go func() {
		_, err := imagebuild.Pack(src, io.MultiWriter(pw, h))
		_ = pw.CloseWithError(err)
		packErr <- err
	}()
	x := slices.Concat(prefix, []string{"tar", "-x", "-C", dir, "-f", "-"})
	res, runErr := r.RunStdin(ctx, pr, nil, x[0], x[1:]...)
	_ = pr.CloseWithError(runErr)
	pErr := <-packErr
	switch {
	case pErr != nil:
		return fmt.Errorf("build image: packing the context: %w", pErr)
	case want != "" && hex.EncodeToString(h.Sum(nil)) != want:
		return fmt.Errorf("build image: the context changed since the image's name was made from it; run lever start again")
	case runErr != nil:
		return fmt.Errorf("build image: unpacking the context in the jail: %w: %s", runErr, podmanFailure(res.Stderr, ""))
	}
	return nil
}

// ImageHeld reports whether the jail's podman holds imageRef.
func ImageHeld(ctx context.Context, r proc.Runner, prefix []string, uid, imageRef string) bool {
	return jailImageID(ctx, r, prefix, uid, imageRef) != ""
}

// ListBuiltImages lists the images of one built repository (lever.local/build-x),
// as name:tag.
func ListBuiltImages(ctx context.Context, r proc.Runner, prefix []string, uid, repo string) ([]string, error) {
	if !regexp.MustCompile(`^lever\.local/build-[a-z0-9][a-z0-9-]{0,62}$`).MatchString(repo) {
		return nil, fmt.Errorf("list built images: %q is not a built image repository", repo)
	}
	a := inJail(prefix, uid, "podman", "images", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+repo)
	res, err := r.Run(ctx, nil, a[0], a[1:]...)
	if err != nil {
		return nil, fmt.Errorf("list built images: %w: %s", err, podmanFailure(res.Stderr, res.Stdout))
	}
	var out []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l = strings.TrimSpace(l); builtRefRE.MatchString(l) {
			out = append(out, l)
		}
	}
	return out, nil
}

// RemoveBuiltImage removes one built image; podman refuses an image a
// container still uses.
func RemoveBuiltImage(ctx context.Context, r proc.Runner, prefix []string, uid, ref string) error {
	if !builtRefRE.MatchString(ref) {
		return fmt.Errorf("remove image: %q is not a name Lever gives a built image", ref)
	}
	a := inJail(prefix, uid, "podman", "rmi", ref)
	if res, err := r.Run(ctx, nil, a[0], a[1:]...); err != nil {
		return fmt.Errorf("remove image: %w: %s", err, podmanFailure(res.Stderr, res.Stdout))
	}
	return nil
}
