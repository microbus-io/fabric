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

package aliased

import (
	"context"

	evt "github.com/microbus-io/fabric/cmd/gencreds/testdata/weird/weirdapi"
)

// hookEvents hooks into events by hand, outside intermediate.go, through an alias of their api package: one on the
// host of its source, and one on another host through a hook held in a variable.
func (svc *Service) hookEvents() (err error) {
	_, err = evt.NewHook(svc).OnSomething(svc.onSomething)
	if err != nil {
		return err
	}
	hook := evt.NewHook(svc)
	_, err = hook.ForHost("relay.host").OnSomething(svc.onSomething)
	return err
}

func (svc *Service) onSomething(ctx context.Context, detail string) (ok bool, err error) {
	return true, nil
}
