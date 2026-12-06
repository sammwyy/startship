package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
)

func (c *cli) runBlueprint(args []string) error {
	if len(args) == 0 || args[0] != "export" && args[0] != "validate" && args[0] != "apply" && args[0] != "sync" {
		return errors.New("expected blueprint export, validate, apply or sync")
	}
	action := args[0]
	flags := flag.NewFlagSet("blueprint "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		flags.SetOutput(c.out)
		flags.PrintDefaults()
		flags.SetOutput(io.Discard)
	}
	workspace := flags.String("workspace", "", "workspace name or ID")
	var project, output, file, prefix, conflict, secretsFile *string
	dryRun := false
	secrets := map[string]string{}
	if action == "export" {
		project = flags.String("project", "", "project name or ID")
		output = flags.String("output", "-", "YAML output file, or - for stdout")
	} else {
		file = flags.String("file", "startship.yaml", "YAML input file, or - for stdin")
		prefix = flags.String("prefix", "", "prefix for resource names")
		if action == "sync" {
			flags.BoolVar(&dryRun, "dry-run", false, "preview reconciliation without making changes")
		} else {
			conflict = flags.String("conflict", "fail", "fail, skip or rename conflicting resources")
		}
		secretsFile = flags.String("secrets-file", "", "path to a JSON object of secret names and values")
		flags.Func("secret", "secret KEY=VALUE (repeatable)", func(arg string) error {
			key, value, ok := strings.Cut(arg, "=")
			if !ok || key == "" {
				return errors.New("expected KEY=VALUE")
			}
			secrets[key] = value
			return nil
		})
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 {
		return errors.New("invalid blueprint options; use --help")
	}
	if action == "export" {
		if (*workspace == "") == (*project == "") {
			return errors.New("provide exactly one of --workspace or --project")
		}
		kind, name := "workspaces", *workspace
		if *project != "" {
			kind, name = "projects", *project
		}
		id, err := c.resolve(kind, name)
		if err != nil {
			return err
		}
		return c.exportBlueprint(kind+"/"+url.PathEscape(id)+"/blueprint", *output)
	}
	if *workspace == "" {
		return errors.New("--workspace is required")
	}
	if conflict != nil && *conflict != "fail" && *conflict != "skip" && *conflict != "rename" {
		return errors.New("--conflict must be fail, skip or rename")
	}
	if *secretsFile != "" {
		data, err := blueprintReadFile(*secretsFile, nil)
		if err != nil {
			return err
		}
		var values map[string]string
		if json.Unmarshal(data, &values) != nil || values == nil {
			return errors.New("secrets file must be a JSON object of string values")
		}
		for key, value := range values {
			if _, exists := secrets[key]; !exists {
				secrets[key] = value
			}
		}
	}
	yml, err := blueprintReadFile(*file, c.in)
	if err != nil {
		return err
	}
	id, err := c.resolve("workspaces", *workspace)
	if err != nil {
		return err
	}
	body := map[string]any{"yaml": string(yml), "prefix": *prefix, "secrets": secrets}
	if action == "sync" {
		body["mode"] = "sync"
		action = "apply"
		if dryRun {
			action = "validate"
		}
	} else {
		body["conflict"] = *conflict
	}
	result, err := c.request(http.MethodPost, "workspaces/"+url.PathEscape(id)+"/blueprint/"+action, body)
	if err != nil {
		return err
	}
	return c.printBlueprintPreview(result)
}

func blueprintReadFile(path string, stdin io.Reader) ([]byte, error) {
	if path != "-" || stdin == nil {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		stdin = f
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 1<<20+1))
	if len(data) > 1<<20 {
		return nil, errors.New("blueprint input exceeds 1 MiB")
	}
	return data, err
}

func (c *cli) exportBlueprint(path, output string) error {
	resp, err := c.doAPI(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var body struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return fmt.Errorf("%s: %s", resp.Status, body.Error)
	}
	if err := c.readCredentials(resp); err != nil {
		return err
	}
	if output == "-" {
		_, err = io.Copy(c.out, resp.Body)
		return err
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(output, data, 0600)
}

func (c *cli) printBlueprintPreview(result any) error {
	if c.raw {
		return c.print(result)
	}
	preview, ok := result.(map[string]any)
	if !ok {
		return errors.New("invalid blueprint response")
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ACTION\tRESOURCE\tNAME\tREASON")
	if changes, ok := preview["changes"].([]any); ok {
		for _, change := range changes {
			if row, ok := change.(map[string]any); ok {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", field(row, "action"), field(row, "kind"), field(row, "name"), field(row, "reason"))
			}
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if keys, ok := preview["required_secrets"].([]any); ok && len(keys) > 0 {
		fmt.Fprintln(c.out, "Required secrets:")
		for _, key := range keys {
			fmt.Fprintf(c.out, "  %s\n", key)
		}
	}
	if notes, ok := preview["notes"].([]any); ok {
		for _, note := range notes {
			fmt.Fprintf(c.out, "Note: %s\n", note)
		}
	}
	_, err := fmt.Fprintf(c.out, "Can apply: %t\n", preview["can_apply"] == true)
	return err
}
