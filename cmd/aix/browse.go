package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// cmdBrowse opens the web UI of the sandbox in a Chromium-based browser
// with its own profile, which can reach only the sandbox.
//
// The pages of the web UI come from the sandbox, and they run in the
// browser on the laptop. In a normal browser, a page can send requests
// from the network position of the laptop: to hosts of the tailnet that
// the laptop can reach and the sandbox cannot, to the LAN, and to
// services on the laptop. Thus webdiff would let the sandbox reach more
// than its own network policy permits. In the browser of aix browse,
// pages reach only the sandbox, so webdiff does not add to the reach of
// the sandbox. The profile also has no logins and no cookies of other
// sites.
func cmdBrowse(cfg *config, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: aix browse")
	}
	web, err := cfg.webURL()
	if err != nil {
		return err
	}
	browser, err := findBrowser(cfg)
	if err != nil {
		return err
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	dataDir := filepath.Join(base, "aix", "browser")
	if err := writeBrowserPrefs(dataDir); err != nil {
		return err
	}
	cmd := exec.Command(browser, append(browserArgs(web, dataDir), "--new-window", web+"/")...)
	if err := cmd.Start(); err != nil {
		return err
	}
	return done(map[string]any{
		"web": web,
	}, "Opened "+web+"/ in an isolated browser.")
}

// browserArgs are the arguments of the browser for the web UI at web.
// The browser sends each request through a proxy that does not exist,
// except the requests to the host of web. The browser does not fall back
// to a direct connection when the proxy fails. "<-loopback>" stops the
// browser from connecting to loopback addresses directly, which it does
// by default. WebRTC can use UDP outside the proxy, so that is off.
func browserArgs(web, dataDir string) []string {
	host := web
	if u, err := url.Parse(web); err == nil {
		host = u.Hostname()
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return []string{
		"--user-data-dir=" + dataDir,
		"--proxy-server=http://proxy.invalid:1",
		"--proxy-bypass-list=<-loopback>;" + host,
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--no-first-run",
		"--no-default-browser-check",
	}
}

// writeBrowserPrefs makes the profile in dataDir, if it is not there,
// with preferences that ask before each download, so that a page cannot
// write a file on the laptop without a click.
func writeBrowserPrefs(dataDir string) error {
	prefs := filepath.Join(dataDir, "Default", "Preferences")
	if _, err := os.Stat(prefs); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(prefs), 0700); err != nil {
		return err
	}
	b, err := json.Marshal(map[string]any{
		"download": map[string]any{
			"prompt_for_download": true,
			"default_directory":   filepath.Join(dataDir, "downloads"),
		},
	})
	if err != nil {
		return err
	}
	return os.WriteFile(prefs, b, 0600)
}

// findBrowser returns the browser of the config, or the first
// Chromium-based browser that it finds.
func findBrowser(cfg *config) (string, error) {
	if cfg.browser != "" {
		return cfg.browser, nil
	}
	if runtime.GOOS == "darwin" {
		for _, app := range []string{
			"Google Chrome.app/Contents/MacOS/Google Chrome",
			"Chromium.app/Contents/MacOS/Chromium",
			"Brave Browser.app/Contents/MacOS/Brave Browser",
			"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		} {
			p := filepath.Join("/Applications", app)
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no Chromium-based browser found; set browser in the config")
}
