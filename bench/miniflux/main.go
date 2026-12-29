// Command miniflux plays several people reading news in Miniflux, through its
// public API. It also serves the feeds they read, since the test machine should
// not fetch from other people's sites.
package main

import (
	"bytes"
	"encoding/base64"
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

var base = flag.String("url", "http://127.0.0.1:8089", "Miniflux")

type client struct{ user, pass, key string }

func (c client) call(method, path string, in, out any) error {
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
	if c.key != "" {
		req.Header.Set("X-Auth-Token", c.key)
	} else {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.user+":"+c.pass)))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s %s", method, path, resp.Status, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

type entries struct {
	Entries []struct {
		ID     int64  `json:"id"`
		FeedID int64  `json:"feed_id"`
		Status string `json:"status"`
	} `json:"entries"`
}

func main() {
	users := flag.Int("users", 12, "people")
	feeds := flag.Int("feeds", 4, "feeds per person")
	length := flag.Duration("for", 25*time.Second, "how long to read")
	seed := flag.Uint64("seed", 1, "random seed")
	think := flag.Duration("think", 60*time.Millisecond, "mean pause between requests")
	flag.Parse()

	var served atomic.Int64
	go http.ListenAndServe("127.0.0.1:8090", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 30 + served.Add(1)/8 // new items appear as time passes
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Feed %s</title><link>http://127.0.0.1:8090%s</link>`, r.URL.Path, r.URL.Path)
		for i := n; i > n-30; i-- {
			fmt.Fprintf(w, `<item><title>Item %d</title><link>http://127.0.0.1:8090%s/%d</link><guid>%s-%d</guid><description>text %d</description></item>`, i, r.URL.Path, i, r.URL.Path, i, i)
		}
		fmt.Fprint(w, `</channel></rss>`)
	}))
	time.Sleep(100 * time.Millisecond)

	admin := client{user: "admin", pass: "admin123"}
	var wg sync.WaitGroup
	var n, failed atomic.Int64
	run := time.Now().Unix() // earlier runs left their users behind
	start := make(chan struct{})
	var end time.Time
	var ready sync.WaitGroup
	for u := 0; u < *users; u++ {
		name := fmt.Sprintf("reader%d-%d-%d", *seed, run, u)
		if err := admin.call("POST", "/v1/users", map[string]any{"username": name, "password": "secret123"}, nil); err != nil {
			log.Fatal(err)
		}
		wg.Add(1)
		ready.Add(1)
		go func() {
			defer wg.Done()
			c := client{user: name, pass: "secret123"}
			rng := rand.New(rand.NewPCG(*seed, uint64(u)))
			var key struct {
				Token string `json:"token"`
			}
			if err := c.call("POST", "/v1/api-keys", map[string]any{"description": "bench"}, &key); err != nil {
				log.Fatal(err)
			}
			c.key = key.Token
			var cats []struct {
				ID int64 `json:"id"`
			}
			c.call("GET", "/v1/categories", nil, &cats)
			var ids []int64
			for f := 0; f < *feeds; f++ {
				var out struct {
					ID int64 `json:"feed_id"`
				}
				if err := c.call("POST", "/v1/feeds", map[string]any{"feed_url": fmt.Sprintf("http://127.0.0.1:8090/%s/%d", name, f), "category_id": cats[0].ID}, &out); err != nil {
					log.Fatal(err)
				}
				ids = append(ids, out.ID)
			}
			ready.Done()
			<-start
			for time.Now().Before(end) {
				if err := session(c, rng, ids); err != nil {
					failed.Add(1)
					log.Print(err)
				}
				n.Add(1)
				time.Sleep(time.Duration(rng.ExpFloat64() * float64(*think)))
			}
		}()
	}
	ready.Wait()
	end = time.Now().Add(*length)
	close(start)
	wg.Wait()
	fmt.Printf("%d actions, %d failed\n", n.Load(), failed.Load())
}

// session is one thing a person does: a screen, a click, and what the page then
// asks for.
func session(c client, rng *rand.Rand, feeds []int64) error {
	feed := feeds[rng.IntN(len(feeds))]
	var e entries
	switch x := rng.IntN(100); {
	case x < 30: // open the unread list
		if err := c.call("GET", "/v1/entries?status=unread&limit=30&order=published_at&direction=desc", nil, &e); err != nil {
			return err
		}
		return c.call("GET", "/v1/feeds/counters", nil, nil)
	case x < 60: // open a feed, read an item, see the counters
		if err := c.call("GET", fmt.Sprintf("/v1/feeds/%d/entries?limit=20", feed), nil, &e); err != nil || len(e.Entries) == 0 {
			return err
		}
		id := e.Entries[rng.IntN(len(e.Entries))].ID
		if err := c.call("GET", fmt.Sprintf("/v1/entries/%d", id), nil, nil); err != nil {
			return err
		}
		if err := c.call("PUT", "/v1/entries", map[string]any{"entry_ids": []int64{id}, "status": "read"}, nil); err != nil {
			return err
		}
		return c.call("GET", "/v1/feeds/counters", nil, nil)
	case x < 70: // star an item and look at it
		if err := c.call("GET", fmt.Sprintf("/v1/feeds/%d/entries?limit=20", feed), nil, &e); err != nil || len(e.Entries) == 0 {
			return err
		}
		id := e.Entries[rng.IntN(len(e.Entries))].ID
		if err := c.call("PUT", fmt.Sprintf("/v1/entries/%d/bookmark", id), nil, nil); err != nil {
			return err
		}
		return c.call("GET", fmt.Sprintf("/v1/entries/%d", id), nil, nil)
	case x < 80:
		return c.call("GET", "/v1/feeds", nil, nil)
	case x < 88:
		if err := c.call("PUT", fmt.Sprintf("/v1/feeds/%d/refresh", feed), nil, nil); err != nil {
			return err
		}
		return c.call("GET", fmt.Sprintf("/v1/feeds/%d", feed), nil, nil)
	case x < 94:
		return c.call("GET", "/v1/entries?search=item&limit=10", nil, nil)
	default:
		return c.call("GET", "/v1/me", nil, nil)
	}
}
