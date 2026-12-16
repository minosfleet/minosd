//go:build devtool

// Command draftcheck checks that the draft release of a tag carries the
// named assets. It reads the releases of GITHUB_REPOSITORY through the
// GitHub API (GITHUB_API_URL, default https://api.github.com) with the
// token in GH_TOKEN: a draft is listed to a token that may write contents.
//
// Usage: go run -tags devtool ./build/release/draftcheck -tag vX.Y.Z attach.sh ...
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

func main() {
	tag := flag.String("tag", "", "the release's tag")
	flag.Parse()
	err := run(http.DefaultClient, cmp.Or(os.Getenv("GITHUB_API_URL"), "https://api.github.com"),
		os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GH_TOKEN"), *tag, flag.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, "draftcheck:", err)
		os.Exit(1)
	}
}

type release struct {
	TagName string `json:"tag_name"`
	Draft   bool   `json:"draft"`
	Assets  []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"assets"`
}

func run(c *http.Client, api, repo, token, tag string, assets []string) error {
	if repo == "" || token == "" || tag == "" || len(assets) == 0 {
		return errors.New("needs GITHUB_REPOSITORY, GH_TOKEN, -tag and the assets' names")
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimSuffix(api, "/")+"/repos/"+repo+"/releases?per_page=100", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	c.Timeout = time.Minute
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("the releases could not be read: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the releases could not be read: GitHub answered %d", resp.StatusCode)
	}
	var all []release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&all); err != nil {
		return fmt.Errorf("the releases could not be read: %w", err)
	}
	i := slices.IndexFunc(all, func(r release) bool { return r.TagName == tag && r.Draft })
	if i < 0 {
		return fmt.Errorf("no draft release of %s", tag)
	}
	var missing []string
	for _, name := range assets {
		if !slices.ContainsFunc(all[i].Assets, func(a struct {
			Name  string `json:"name"`
			State string `json:"state"`
		}) bool {
			return a.Name == name && a.State == "uploaded"
		}) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the draft release of %s carries no %s", tag, strings.Join(missing, ", "))
	}
	fmt.Printf("the draft release of %s carries %s\n", tag, strings.Join(assets, ", "))
	return nil
}
