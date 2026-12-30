package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["chart"] = command.Command{NoConfig: true, Run: func(_ context.Context, _ command.Env, args []string) error { return writeChart(args) },
		Help: "--name NAME --version VERSION --dir DIR: write the Chart.yaml of a new Helm chart into a folder; never overwrites one, and merges and applies nothing"}
}

var (
	// A Service or a Deployment often gets the name of its chart, and Kubernetes takes no other names for a Service.
	chartName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// Semantic Versioning 2.0.0. Helm cannot read a number above 64 bits; 18 digits always fit.
	chartVersion = regexp.MustCompile(`^(0|[1-9]\d{0,17})(\.(0|[1-9]\d{0,17})){2}` +
		`(-(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
)

func writeChart(args []string) error {
	flags := flag.NewFlagSet("chart", flag.ContinueOnError)
	name := flags.String("name", "", "name of the chart")
	version := flags.String("version", "", "version of the chart, such as 0.1.0")
	dir := flags.String("dir", "", "folder that gets the Chart.yaml; it has to exist")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := command.None(flags.Args()); err != nil {
		return err
	}
	if !chartName.MatchString(*name) {
		return fmt.Errorf("--name %q is no name for a chart: it takes up to 63 lowercase letters, digits and dashes, begins with a letter and does not end with a dash", *name)
	}
	// helm lint wants a version above 0.0.0-0.
	if core, _, _ := strings.Cut(*version, "+"); !chartVersion.MatchString(*version) || core == "0.0.0-0" {
		return fmt.Errorf("--version %q is no version for a chart: it takes a semantic version above 0.0.0-0, such as 0.1.0", *version)
	}
	if *dir == "" {
		return errors.New("--dir is missing: name the folder that gets the Chart.yaml")
	}
	file := filepath.Join(*dir, "Chart.yaml")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) // O_EXCL also refuses a link, and one to nothing
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("nothing was written, because the folder already has a Chart.yaml: %w", err)
	}
	if err != nil {
		return err
	}
	// In quotes, a name such as null stays a text.
	_, err = fmt.Fprintf(f, "apiVersion: v2\nname: %q\nversion: %q\n", *name, *version)
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, os.Remove(file)) // half a file would stop the next try
	}
	fmt.Println("wrote", file)
	return nil
}
