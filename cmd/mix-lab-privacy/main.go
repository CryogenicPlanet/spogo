// spogo-private changes only an explicitly named playlist's base ACL to BLOCKED.
// No track edits, playback changes, member removals, or authentication output.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/steipete/spogo/internal/app"
	"github.com/steipete/spogo/internal/cookies"
	"github.com/steipete/spogo/internal/spotify"
)

func main() {
	id := flag.String("playlist", "", "Required exact playlist ID (not URL).")
	name := flag.String("expect-name", "", "Required exact existing name precondition.")
	apply := flag.Bool("apply", false, "Actually make the named playlist private; default is read-only dry run.")
	flag.Parse()
	if err := run(*id, *name, *apply); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(id, name string, apply bool) error {
	if !regexp.MustCompile(`^[A-Za-z0-9]{22}$`).MatchString(id) || name == "" {
		return fmt.Errorf("valid playlist ID and expected name required")
	}
	ctx, err := app.NewContext(app.Settings{Timeout: 20 * time.Second})
	if err != nil {
		return err
	}
	path := ctx.Profile.CookiePath
	if path == "" {
		path = ctx.ResolveCookiePath()
	}
	provider := spotify.CookieTokenProvider{Source: cookies.FileSource{Path: path}, Timeout: 20 * time.Second}
	token, err := provider.Token(context.Background())
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(method, path string, payload any) (map[string]any, error) {
		var data []byte
		if payload != nil {
			data, err = json.Marshal(payload)
			if err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequest(method, "https://spclient.wg.spotify.com"+path, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("privacy HTTP%d (retry-after=%s)", resp.StatusCode, resp.Header.Get("Retry-After"))
		}
		var result map[string]any
		if err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&result); err != nil && err != io.EOF {
			return nil, err
		}
		return result, nil
	}
	meta, err := request("GET", "/playlist/v2/playlist/"+id+"?decorate=attributes", nil)
	if err != nil {
		return err
	}
	attrs, _ := meta["attributes"].(map[string]any)
	if attrs["name"] != name {
		return fmt.Errorf("playlist name precondition failed; nothing changed")
	}
	path = "/playlist-permission/v1/playlist/" + id + "/permission/base"
	permission, err := request("GET", path, nil)
	if err != nil {
		return err
	}
	if permission["permissionLevel"] != "BLOCKED" {
		if !apply {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"playlist_id": id, "name": name, "base_permission": permission["permissionLevel"], "desired_permission": "BLOCKED", "applied": false, "verified": false, "status": "dry_run"})
		}
		if permission["revision"] == nil {
			return fmt.Errorf("base permission revision missing; nothing changed")
		}
		permission["permissionLevel"] = "BLOCKED"
		if _, err = request("POST", path, permission); err != nil {
			return err
		}
	}
	after, err := request("GET", path, nil)
	if err != nil {
		return err
	}
	if after["permissionLevel"] != "BLOCKED" {
		return fmt.Errorf("privacy readback did not confirm BLOCKED")
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"playlist_id": id, "name": name, "base_permission": "BLOCKED", "verified": true})
}
