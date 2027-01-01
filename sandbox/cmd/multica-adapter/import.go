package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/multica"
)

// The files in the volume of the adapter. All but setupFile have the names that they
// had in the volumes of the broker.
const (
	settingsFile = "multica.json"       // the addresses that the person gave on the page
	skillsFile   = "skills.json"        // the state of the clean-up of the old skills
	switchFile   = "sandboxes.json"     // the workspaces whose agents use gc-task
	setupFile    = "multica-setup.json" // what the adapter knows about Multica
	secretsDir   = "secrets"
	sealMark     = ".sealed" // the tokens are encrypted
)

func command(data string, args []string, out io.Writer) error {
	switch args[0] {
	case "import":
		fs := flag.NewFlagSet("import", flag.ContinueOnError)
		settings := fs.String("settings", "/from/settings", "folder with multica.json, skills.json and onboarding.json of the broker")
		secrets := fs.String("secrets", "/from/secrets", "folder with the tokens that the broker keeps")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return importFrom(data, *settings, *secrets, out)
	case "check":
		proxy := "http://127.0.0.1:8094"
		if len(args) > 1 {
			proxy = args[1]
		}
		return check(proxy, out)
	}
	return fmt.Errorf("unknown command %q: it is import or check", args[0])
}

// importFrom makes the settings in the volume of the adapter the same as those of a
// broker that had Multica inside. It only reads the files of the broker, so that the
// broker can come back. from-inside.sh calls it at each update from such a version.
func importFrom(data, settings, secrets string, out io.Writer) error {
	from, to := &filestore.Secrets{Dir: secrets}, &filestore.Secrets{Dir: filepath.Join(data, secretsDir)}
	for _, name := range []string{multica.DaemonSecret, multica.BrokerSecret} {
		v, err := from.Get(name)
		switch {
		case errors.Is(err, os.ErrNotExist):
			err = to.Delete(name)
		case err == nil:
			err = to.Set(name, v)
		}
		if err != nil {
			return err
		}
	}
	var state struct {
		Multica json.RawMessage `json:"multica"`
	}
	b, err := os.ReadFile(filepath.Join(settings, "onboarding.json"))
	if err == nil {
		err = json.Unmarshal(b, &state)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err // the new broker reads this file also
	}
	if err := put(filepath.Join(data, setupFile), state.Multica); err != nil {
		return err
	}
	for _, name := range []string{skillsFile, settingsFile} { // the settings are the last part, as in a save
		b, err := os.ReadFile(filepath.Join(settings, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := put(filepath.Join(data, name), b); err != nil {
			return err
		}
	}
	v := (&multica.Settings{Store: to, File: filepath.Join(data, settingsFile)}).View() // checks that the tokens belong to the address
	switch {
	case v.Fault != "":
		return fmt.Errorf("the Multica settings of the page cannot be used: %s", v.Fault)
	case v.Source == "":
		_, err = fmt.Fprintln(out, "The page has no Multica settings.")
	default:
		_, err = fmt.Fprintln(out, "The adapter has the Multica settings of the page.")
	}
	return err
}

// put writes b, or removes the file when there is nothing.
func put(file string, b []byte) error {
	if len(b) > 0 {
		return filestore.Write(file, b)
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// check looks if the proxy of the adapter that runs gets to Multica. A broker that had
// Multica inside has the same proxy, with the same texts.
func check(proxy string, out io.Writer) error {
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Get(proxy + "/api/me") // with no token
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		_, err = fmt.Fprintln(out, "Multica answers.")
	case strings.Contains(string(body), multica.NoSettings):
		_, err = fmt.Fprintln(out, multica.NoSettings)
	default:
		return fmt.Errorf("Multica does not answer as it must: HTTP %d, not 401", resp.StatusCode)
	}
	return err
}
