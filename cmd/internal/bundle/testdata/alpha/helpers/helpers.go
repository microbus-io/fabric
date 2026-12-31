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

// Package helpers is code in the directory of alpha that other microservices may use too.
package helpers

import (
	"context"

	"github.com/microbus-io/fabric/cmd/internal/bundle/testdata/beta/betaapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
)

// Default is the microservice that SaveDefault saves with.
var Default service.Publisher

// Save saves with the microservice that it is given.
func Save(ctx context.Context, svc service.Publisher) error {
	return betaapi.NewClient(svc).Save(ctx, "x")
}

// SaveDefault saves with Default.
func SaveDefault(ctx context.Context) error {
	return betaapi.NewClient(Default).Save(ctx, "x")
}

// Store saves with the microservice that it keeps.
type Store struct {
	svc service.Publisher
}

// NewStore returns a store that keeps the microservice.
func NewStore(svc service.Publisher) *Store {
	return &Store{svc: svc}
}

// Save saves with the microservice that the store keeps.
func (s *Store) Save(ctx context.Context) error {
	return betaapi.NewClient(s.svc).Save(ctx, "x")
}

// Config has the microservice that Run saves with.
type Config struct {
	Bus service.Publisher
}

// Run saves with the microservice of the config.
func Run(ctx context.Context, config Config) error {
	return betaapi.NewClient(config.Bus).Save(ctx, "x")
}

// Saver saves with the microservice of its field.
type Saver struct {
	Bus service.Publisher
}

// Do saves with the microservice of the saver.
func (s Saver) Do(ctx context.Context) error {
	return betaapi.NewClient(s.Bus).Save(ctx, "x")
}

// Mint calls a trust root with the microservice that it is given, in a function literal.
var Mint = func(ctx context.Context, svc service.Publisher) error {
	_, err := svc.Request(ctx, pub.POST("https://beta.fixture:666/mint"))
	return err
}
