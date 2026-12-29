// Command gitea plays several developers working on issues in Gitea, through its
// public API.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

var base = flag.String("url", "http://127.0.0.1:3111/api/v1", "Gitea API")

func call(user, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, *base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if len(user) > 30 { // a token
		req.Header.Set("Authorization", "token "+user)
	} else {
		req.SetBasicAuth(user, "secret-pass-123")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s %.200s", method, path, resp.Status, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func main() {
	users := flag.Int("users", 10, "developers")
	length := flag.Duration("for", 25*time.Second, "how long to work")
	seed := flag.Uint64("seed", 1, "random seed")
	think := flag.Duration("think", 80*time.Millisecond, "mean pause between actions")
	flag.Parse()
	run := time.Now().Unix()
	var names, tokens []string
	for u := 0; u < *users; u++ {
		name := fmt.Sprintf("dev%d-%d-%d", *seed, run, u)
		if err := call("root1", "POST", "/admin/users", map[string]any{"username": name, "password": "secret-pass-123",
			"email": name + "@example.com", "must_change_password": false}, nil); err != nil {
			log.Fatal(err)
		}
		var t struct {
			Token string `json:"sha1"`
		}
		if err := call(name, "POST", "/users/"+name+"/tokens", map[string]any{"name": "bench", "scopes": []string{"all"}}, &t); err != nil {
			log.Fatal(err)
		}
		if err := call(t.Token, "POST", "/user/repos", map[string]any{"name": "project"}, nil); err != nil {
			log.Fatal(err)
		}
		for i := 0; i < 6; i++ {
			if err := call(t.Token, "POST", "/repos/"+name+"/project/issues", map[string]any{"title": fmt.Sprintf("first %d", i), "body": "text"}, nil); err != nil {
				log.Fatal(err)
			}
		}
		names, tokens = append(names, name), append(tokens, t.Token)
	}
	end := time.Now().Add(*length)
	var n, failed atomic.Int64
	var wg sync.WaitGroup
	for u := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(*seed, uint64(u)))
			for time.Now().Before(end) {
				owner := names[u]
				if rng.IntN(3) == 0 { // look at a colleague's project
					owner = names[rng.IntN(len(names))]
				}
				if err := act(tokens[u], "/repos/"+owner+"/project", rng); err != nil {
					failed.Add(1)
					log.Print(err)
				}
				n.Add(1)
				time.Sleep(time.Duration(rng.ExpFloat64() * float64(*think)))
			}
		}()
	}
	wg.Wait()
	fmt.Printf("%d actions, %d failed\n", n.Load(), failed.Load())
}

func act(tok, repo string, rng *rand.Rand) error {
	issue := fmt.Sprintf("%s/issues/%d", repo, 1+rng.IntN(6))
	switch x := rng.IntN(100); {
	case x < 20:
		return call(tok, "GET", repo+"/issues?state=open&limit=20", nil, nil)
	case x < 45:
		if err := call(tok, "GET", issue, nil, nil); err != nil {
			return err
		}
		return call(tok, "GET", issue+"/comments", nil, nil)
	case x < 60: // comment, then see the thread
		if err := call(tok, "POST", issue+"/comments", map[string]any{"body": fmt.Sprintf("note %d", rng.Int())}, nil); err != nil {
			return err
		}
		return call(tok, "GET", issue+"/comments", nil, nil)
	case x < 68: // open an issue, then see it
		var out struct {
			Number int `json:"number"`
		}
		if err := call(tok, "POST", repo+"/issues", map[string]any{"title": fmt.Sprintf("bug %d", rng.Int()), "body": "text"}, &out); err != nil {
			return err
		}
		return call(tok, "GET", fmt.Sprintf("%s/issues/%d", repo, out.Number), nil, nil)
	case x < 80:
		return call(tok, "GET", repo, nil, nil)
	case x < 88: // star, then see the count
		if err := call(tok, "PUT", "/user/starred"+repo[len("/repos"):], nil, nil); err != nil {
			return err
		}
		return call(tok, "GET", repo, nil, nil)
	case x < 94:
		return call(tok, "GET", "/notifications?all=true", nil, nil)
	default:
		return call(tok, "GET", "/user/repos", nil, nil)
	}
}
