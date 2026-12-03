package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
)

func (c *cli) uploadProjectSource(method, endpoint, filename string, project map[string]string) error {
	in, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 512<<20 {
		return fmt.Errorf("choose a ZIP file no larger than 512 MiB")
	}
	body, err := os.CreateTemp("", "startship-project-source-*")
	if err != nil {
		return err
	}
	defer os.Remove(body.Name())
	defer body.Close()
	m := multipart.NewWriter(body)
	fields, err := m.CreateFormField("project")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(fields).Encode(project); err != nil {
		return err
	}
	file, err := m.CreateFormFile("archive", filepath.Base(filename))
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, in); err != nil {
		return err
	}
	if err := m.Close(); err != nil {
		return err
	}
	resp, err := c.doAPIReader(method, endpoint, body, m.FormDataContentType())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result map[string]any
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	if resp.StatusCode >= 300 {
		if message := field(result, "error"); message != "" {
			return fmt.Errorf("%s: %s", resp.Status, message)
		}
		return fmt.Errorf("API: %s", resp.Status)
	}
	if err != nil {
		return err
	}
	if err := c.readCredentials(resp); err != nil {
		return err
	}
	return c.print(result)
}
