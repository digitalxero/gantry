package gantry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type updateCommand struct {
	version string
	list    bool
}

func (cmd *updateCommand) validate() error {
	if cmd.version != "" {
		cmd.version = strings.TrimPrefix(cmd.version, "v")
		if cmd.list || !stableVersion(cmd.version) {
			return errors.New("use upgrade --list or upgrade --version vX.Y.Z")
		}
	}
	return nil
}

func (cmd updateCommand) run(ctx context.Context, out io.Writer) error {
	c := gitlabReleases()
	// Service processes never forward environment credentials for discovery.
	c.token = os.Getenv("GITLAB_TOKEN")
	if c.token == "" {
		c.token = os.Getenv("GL_TOKEN")
	}
	if cmd.list {
		releases, err := c.list(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Installed: %s · %s\n", version, binaryName())
		for _, r := range releases {
			status := "unavailable"
			if r.supports(binaryName()) {
				status = "available"
			}
			if r.Tag == "v"+version {
				status = "installed"
			}
			fmt.Fprintf(out, "%s\t%s\t%s\n", r.Tag, strings.SplitN(r.Date, "T", 2)[0], status)
		}
		return nil
	}
	target, err := c.resolve(ctx, cmd.version)
	if err != nil {
		return err
	}
	if version == target.Version || (cmd.version == "" && !newer(target.Version, version)) {
		fmt.Fprintf(out, "Gantry %s is up to date.\n", version)
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(self)
	if err != nil {
		return err
	}
	if path == "/usr/bin/gantry" {
		return errors.New("update the system package with apt or dnf")
	}
	fmt.Fprintf(out, "Verifying Gantry %s → %s for %s\n", version, target.Version, binaryName())
	installed, err := c.replace(ctx, target, path)
	if err != nil {
		return err
	}
	if installed != path {
		fmt.Fprintf(out, "Close Gantry and rename %s to %s to finish.\n", installed, path)
	} else {
		fmt.Fprintf(out, "Installed Gantry %s. Restart any running services to load it.\n", target.Version)
	}
	return nil
}
