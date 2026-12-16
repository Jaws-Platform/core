package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/Jaws-Platform/core/internal/provider/gpuinstall"
)

func installGPU(args []string, out, stderr io.Writer) error {
	fs := flag.NewFlagSet("job install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := map[string]string{}
	for k, help := range map[string]string{"source": "private directory containing site.json, enrollment and role inputs", "site-sha256": "independently reviewed SHA-256 of site.json", "role": "worker, verifier, inspector, watchdog, observer or guard", "output": "new directory inside a protected parent"} {
		fs.Func(k, help, func(s string) error {
			if opts[k] != "" || strings.TrimSpace(s) == "" {
				return errors.New("expected one nonempty value")
			}
			opts[k] = s
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || len(opts) != 4 {
		return errors.New("expected --source, --site-sha256, --role and --output")
	}
	root, err := gpuinstall.ReadRoot(os.Getenv("JAWS_GPU_ROOT"))
	if err != nil || len(root) != 32 {
		return errors.New("missing GPU installation root")
	}
	report, err := gpuinstall.Prepare(opts["source"], opts["site-sha256"], opts["role"], opts["output"], root)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
