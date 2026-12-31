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

package eventsink

import (
	"context"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"sync"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
)

var (
	// Emulated data store - keyed by plane for test isolation
	mux           sync.Mutex
	registrations = make(map[string][]string)
)

/*
Service implements the eventsink.example microservice.

EventSink is an example of a microservice that reacts to the events of another. It handles the events that the event
source microservice fires when a user registers.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
OnAllowRegister blocks the registration of an email that is invalid, already registered, or in the gmail.com or
hotmail.com domains.
*/
func (svc *Service) OnAllowRegister(ctx context.Context, email string) (allow bool, err error) { // MARKER: OnAllowRegister
	svc.LogInfo(ctx, "OnAllowRegister", "email", email)
	email, err = normalizeEmail(email)
	if err != nil {
		return false, nil
	}
	if strings.HasSuffix(email, "@gmail.com") || strings.HasSuffix(email, ".gmail.com") ||
		strings.HasSuffix(email, "@hotmail.com") || strings.HasSuffix(email, ".hotmail.com") {
		return false, nil
	}
	plane := svc.Plane()
	mux.Lock()
	taken := slices.Contains(registrations[plane], email)
	mux.Unlock()
	if taken {
		return false, nil
	}
	return true, nil
}

/*
OnRegistered adds the email to the list of registered users.
*/
func (svc *Service) OnRegistered(ctx context.Context, email string) (err error) { // MARKER: OnRegistered
	svc.LogInfo(ctx, "OnRegistered", "email", email)
	email, err = normalizeEmail(email)
	if err != nil {
		return errors.Trace(err)
	}
	plane := svc.Plane()
	mux.Lock()
	registrations[plane] = append(registrations[plane], email)
	mux.Unlock()
	return nil
}

/*
Registered returns the emails of the registered users.
*/
func (svc *Service) Registered(ctx context.Context) (emails []string, err error) { // MARKER: Registered
	plane := svc.Plane()
	emails = []string{}
	mux.Lock()
	emails = append(emails, registrations[plane]...)
	mux.Unlock()
	return emails, nil
}

// normalizeEmail returns the bare address in lowercase, so that two spellings of an email compare as equal.
func normalizeEmail(email string) (normalized string, err error) {
	address, err := mail.ParseAddress(strings.ToLower(email))
	if err != nil {
		return "", errors.New("invalid email", http.StatusBadRequest)
	}
	return address.Address, nil
}
