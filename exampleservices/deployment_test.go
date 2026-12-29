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

package exampleservices

import (
	"context"
	"testing"

	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/exampleservices/banksupport"
	"github.com/microbus-io/fabric/exampleservices/browser"
	"github.com/microbus-io/fabric/exampleservices/calculator"
	"github.com/microbus-io/fabric/exampleservices/chatbox"
	"github.com/microbus-io/fabric/exampleservices/chatroom"
	"github.com/microbus-io/fabric/exampleservices/creditflow"
	"github.com/microbus-io/fabric/exampleservices/embedder"
	"github.com/microbus-io/fabric/exampleservices/eventsink"
	"github.com/microbus-io/fabric/exampleservices/eventsource"
	"github.com/microbus-io/fabric/exampleservices/flightbooking"
	"github.com/microbus-io/fabric/exampleservices/hello"
	"github.com/microbus-io/fabric/exampleservices/login"
	"github.com/microbus-io/fabric/exampleservices/messaging"
	"github.com/microbus-io/fabric/exampleservices/petstore"
	"github.com/microbus-io/fabric/exampleservices/weather"
	"github.com/microbus-io/fabric/exampleservices/yellowpages"
)

// TestExamples_OnlyInDevelopment checks that the examples, which are open to anyone, refuse to start in LAB and PROD. The one
// exception is helloworld, which exposes nothing.
func TestExamples_OnlyInDevelopment(t *testing.T) {
	t.Parallel()

	type example interface {
		Hostname() string
		SetDeployment(deployment string) error
		OnStartup(ctx context.Context) (err error)
	}
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		for _, svc := range []example{
			banksupport.NewService(),
			browser.NewService(),
			calculator.NewService(),
			chatbox.NewService(),
			chatroom.NewService(),
			creditflow.NewService(),
			embedder.NewService(),
			eventsink.NewService(),
			eventsource.NewService(),
			flightbooking.NewService(),
			hello.NewService(),
			login.NewService(),
			messaging.NewService(),
			petstore.NewService(),
			weather.NewService(),
			yellowpages.NewService(),
		} {
			t.Run(deployment+"/"+svc.Hostname(), func(t *testing.T) {
				assert := testarossa.For(t)
				err := svc.SetDeployment(deployment)
				assert.NoError(err)
				err = svc.OnStartup(t.Context())
				assert.Contains(err, "runs only in LOCAL")
			})
		}
	}
}
