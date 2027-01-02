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
	"math/rand"

	"github.com/go-chef/chef"
)

type cookbookFile struct {
	Checksum    string `json:"checksum"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Specificity string `json:"specificity"`
	URL         string `json:"url"`
}

type cookbook struct {
	CookbookName string         `json:"cookbook_name"`
	Name         string         `json:"name"`
	Version      string         `json:"version"`
	Attributes   []cookbookFile `json:"attributes"`
	Definitions  []cookbookFile `json:"definitions"`
	Files        []cookbookFile `json:"files"`
	Libraries    []cookbookFile `json:"libraries"`
	Providers    []cookbookFile `json:"providers"`
	Recipes      []cookbookFile `json:"recipes"`
	Resources    []cookbookFile `json:"resources"`
	RootFiles    []cookbookFile `json:"root_files"`
	Templates    []cookbookFile `json:"templates"`
	// AllFiles is the only file list the server returns for API version >= 2
	// (chef-server chef_cookbook_version.erl wants_all_files/1); API versions
	// 0 and 1 return the segmented lists above instead.
	AllFiles []cookbookFile `json:"all_files"`
}

// files returns every file of the cookbook version, from all_files when the
// server sent it (API v2+) and from the segmented lists otherwise.
func (ckbk cookbook) files() []cookbookFile {
	if len(ckbk.AllFiles) > 0 {
		return ckbk.AllFiles
	}
	var files []cookbookFile
	for _, segment := range [][]cookbookFile{
		ckbk.Attributes, ckbk.Definitions, ckbk.Files, ckbk.Libraries, ckbk.Recipes,
		ckbk.Providers, ckbk.Resources, ckbk.RootFiles, ckbk.Templates,
	} {
		files = append(files, segment...)
	}
	return files
}

type cookbooks map[string]cookbook

// Note that go-chef provides the ability to download cookbooks, but we've kept our custom implementation
// since that has our modifications to only download a percentage of total files
func (ckbkFile cookbookFile) download(nodeClient *chef.Client, nodeName, chefVersion string, fileDlProbability float64, requests chan *request) {
	ckbkFile.fetch(nodeClient, nodeName, chefVersion, fileDlProbability, requests)
}

// fetch downloads the file with the given probability and reports whether the
// request did not fail (a file that was skipped counts as fine).
func (ckbkFile cookbookFile) fetch(nodeClient *chef.Client, nodeName, chefVersion string, fileDlProbability float64, requests chan *request) bool {
	if rand.Float64() >= fileDlProbability { //nolint:gosec
		return true
	}
	_, err := apiRequest(*nodeClient, nodeName, chefVersion, "GET", ckbkFile.URL, nil, nil, nil, requests) //nolint:bodyclose
	return err == nil
}

func (ckbk cookbook) download(nodeClient *chef.Client, nodeName, chefVersion string, fileDlProbability float64, requests chan *request) {
	for _, ckbkFile := range ckbk.files() {
		ckbkFile.download(nodeClient, nodeName, chefVersion, fileDlProbability, requests)
	}
}

func (ckbks cookbooks) download(nodeClient *chef.Client, nodeName, chefVersion string, fileDlProbability float64, requests chan *request) {
	for _, ckbk := range ckbks {
		ckbk.download(nodeClient, nodeName, chefVersion, fileDlProbability, requests)
	}
}
