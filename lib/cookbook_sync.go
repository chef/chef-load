//
// Copyright:: Copyright 2017-2026 Chef Software, Inc.
// License:: Apache License, Version 2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package chef_load

import (
	"hash/fnv"
	"sync"
	"sync/atomic"

	"github.com/go-chef/chef"
)

// cookbookCache is one simulated node's memory of the cookbook versions it
// has already synced, standing in for a real chef-client's file_cache_path.
// Per cookbook it keeps two hashes (name, name+version): 16 bytes, not
// per-file checksums, so 50k nodes x 10 cookbooks is about 8 MB. A newer
// version of a cookbook replaces the old entry, so the cache never grows past
// the number of distinct cookbooks a node uses.
//
// It needs no lock: a node runs in one goroutine at a time, and the scheduler
// (Start) only hands the node to the next run after the previous one has
// finished, through the ccrCompletion channel.
type cookbookCache struct {
	synced []cookbookStamp
}

type cookbookStamp struct{ name, version uint64 }

func hashString(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func stampFor(name, version string) cookbookStamp {
	return cookbookStamp{name: hashString(name), version: hashString(name + "\x00" + version)}
}

func (c *cookbookCache) has(s cookbookStamp) bool {
	for _, e := range c.synced {
		if e == s {
			return true
		}
	}
	return false
}

func (c *cookbookCache) add(s cookbookStamp) {
	for i, e := range c.synced {
		if e.name == s.name {
			c.synced[i] = s
			return
		}
	}
	c.synced = append(c.synced, s)
}

// newCookbookCache returns the per-node cache for a new node, or nil when the
// configuration never consults it (only download_cookbooks = "first" does).
func newCookbookCache(config *Config) *cookbookCache {
	if config.DownloadCookbooks == "first" {
		return &cookbookCache{}
	}
	return nil
}

// downloadJob is one cookbook version whose files a run may download.
type downloadJob struct {
	stamp  cookbookStamp
	files  []cookbookFile
	failed atomic.Bool
}

// planDownloads decides which of the run's cookbook versions to download and
// with what per-file probability:
//
//	never:  nothing
//	always: every cookbook, every run, with download_cookbooks_scale_factor
//	first:  only versions this node has not synced yet (cache), every file
//
// A nil cache (no node state) counts as cold.
func planDownloads(config *Config, cache *cookbookCache, ckbks map[string]cookbook, idOf func(name string, c cookbook) string) ([]*downloadJob, float64) {
	var jobs []*downloadJob
	chance := config.DownloadCookbooksScaleFactor
	switch config.DownloadCookbooks {
	case "always":
	case "first":
		chance = 1.0
	default:
		return nil, 0
	}
	for name, ckbk := range ckbks {
		stamp := stampFor(name, idOf(name, ckbk))
		if config.DownloadCookbooks == "first" && cache != nil && cache.has(stamp) {
			continue
		}
		jobs = append(jobs, &downloadJob{stamp: stamp, files: ckbk.files()})
	}
	return jobs, chance
}

// finishDownloads records in the node's cache every cookbook that downloaded
// without a failed request; a failed sync is retried on the next run.
func finishDownloads(config *Config, cache *cookbookCache, jobs []*downloadJob) {
	if config.DownloadCookbooks != "first" || cache == nil {
		return
	}
	for _, j := range jobs {
		if !j.failed.Load() {
			cache.add(j.stamp)
		}
	}
}

// downloadSlots is the process-wide cap on concurrent cookbook file downloads
// (max_concurrent_downloads), shared by every simulated run.
var downloadSlots struct {
	mu   sync.Mutex
	size int
	ch   chan struct{}
}

// downloadSemaphore returns the shared semaphore, or nil when unlimited.
func downloadSemaphore(limit int) chan struct{} {
	if limit <= 0 {
		return nil
	}
	downloadSlots.mu.Lock()
	defer downloadSlots.mu.Unlock()
	if downloadSlots.ch == nil || downloadSlots.size != limit {
		downloadSlots.ch, downloadSlots.size = make(chan struct{}, limit), limit
	}
	return downloadSlots.ch
}

// downloadFiles fetches the files of jobs. The calling goroutine is one
// worker; up to download_threads-1 more are started, and with a global cap an
// extra worker only starts if it can take a slot right away, which it then
// holds until it ends. So the number of goroutines and of in-flight requests
// stays bounded no matter how many nodes run at once. Bodies are drained by
// apiRequest, never buffered.
func downloadFiles(config *Config, nodeClient chef.Client, nodeName string, jobs []*downloadJob, chance float64, requests chan *request) {
	var (
		sem = downloadSemaphore(config.MaxConcurrentDownloads)
		mu  sync.Mutex
		ji  int // next job
		fi  int // next file of job ji
		wg  sync.WaitGroup
	)
	next := func() (*downloadJob, cookbookFile, bool) {
		mu.Lock()
		defer mu.Unlock()
		for ji < len(jobs) && fi >= len(jobs[ji].files) {
			ji, fi = ji+1, 0
		}
		if ji >= len(jobs) {
			return nil, cookbookFile{}, false
		}
		fi++
		return jobs[ji], jobs[ji].files[fi-1], true
	}
	work := func(hold bool) {
		for {
			job, file, ok := next()
			if !ok {
				return
			}
			if sem != nil && !hold {
				sem <- struct{}{}
			}
			if !file.fetch(&nodeClient, nodeName, config.ChefVersion, chance, requests) {
				job.failed.Store(true)
			}
			if sem != nil && !hold {
				<-sem
			}
		}
	}
	for i := 1; i < config.DownloadThreads; i++ {
		if sem != nil {
			select {
			case sem <- struct{}{}:
			default:
				// No free slot: the workers running now do the rest.
				i = config.DownloadThreads
				continue
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			work(true)
			if sem != nil {
				<-sem
			}
		}()
	}
	work(false)
	wg.Wait()
}
