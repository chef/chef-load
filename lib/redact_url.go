//
// Copyright:: Copyright 2026 Progress Software Corporation, Inc.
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
	"regexp"
	"strings"

	log "github.com/sirupsen/logrus"
)

// A presigned URL (for example a bookshelf download link) carries a bearer
// credential in its query string, so no log line may contain one. Only the
// logged copy is changed; the request itself keeps its query string.

// redactURL returns u without its query string and fragment, and whether
// anything was removed. Scheme, userinfo, host and path are kept.
func redactURL(u string) (string, bool) {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i], true
	}
	return u, false
}

// urlInText finds absolute URLs inside free text such as the message of a
// *url.Error (`Get "https://host/path?X-Amz-Signature=...": EOF`).
var urlInText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>` + "`" + `]+`)

// quotedURLInText is the quoted form `"https://host/a b?q"` that *url.Error
// and url.Parse errors use; a quoted URL may contain spaces.
var quotedURLInText = regexp.MustCompile(`"[A-Za-z][A-Za-z0-9+.-]*://[^"]*"`)

// redactURLsInText strips the query string and fragment from every absolute
// URL found in s.
func redactURLsInText(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	s = quotedURLInText.ReplaceAllStringFunc(s, func(m string) string {
		r, _ := redactURL(m[1 : len(m)-1])
		return `"` + r + `"`
	})
	return urlInText.ReplaceAllStringFunc(s, func(m string) string {
		r, _ := redactURL(m)
		return r
	})
}

// urlRedactHook scrubs URLs from the message and from every string or error
// field of every line the logger writes, so an error that embeds a URL
// (*url.Error) cannot leak a query string through any call site.
type urlRedactHook struct{}

func (urlRedactHook) Levels() []log.Level { return log.AllLevels }

func (urlRedactHook) Fire(e *log.Entry) error {
	e.Message = redactURLsInText(e.Message)
	for k, v := range e.Data {
		switch val := v.(type) {
		case string:
			e.Data[k] = redactURLsInText(val)
		case error:
			if s := val.Error(); strings.Contains(s, "://") {
				e.Data[k] = redactURLsInText(s)
			}
		}
	}
	return nil
}

func init() {
	logger.AddHook(urlRedactHook{})
	log.AddHook(urlRedactHook{})
}
