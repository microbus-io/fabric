/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// installskills installs the rules and skills that its own release of Microbus ships for coding agents into the project
// in the current directory. It overwrites the framework's rules files and replaces the framework's skills, and leaves
// the project's own as they are. The upgrade-microbus and init-project skills invoke it.
package main

import (
	"fmt"
	"os"
)

func main() {
	src, err := releaseDir()
	if err != nil {
		fail(err)
	}
	err = install(src, ".")
	if err != nil {
		fail(err)
	}
	fmt.Printf("Installed the rules and skills of %s\n", src)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "installskills: %v\n", err)
	os.Exit(1)
}
