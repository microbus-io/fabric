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

/*
Installskills installs the rules and skills that Microbus ships for coding agents into the .claude directory of a project.
They are those of the release of Microbus that installskills itself is from.

Usage:

	installskills

Run it from the root of the project, where go.mod is. It takes no arguments.

Installskills overwrites the rules of the framework and replaces its skills, including any changes that you made to them,
and deletes the framework's skills that the release no longer ships. It leaves the rules and skills of the project itself
as they are. If a skill of the project has the same name as one of the framework's, installskills changes nothing and
fails with an error that names the skill.
*/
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
