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

package alphaapi

import (
	"context"
	"time"

	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
)

// LoadTwice loads twice, to test a method of the client that is written by hand.
func (_c Client) LoadTwice(ctx context.Context, id string) (err error) {
	_, err = _c.Load(ctx, id)
	if err != nil {
		return err
	}
	_, err = _c.Load(ctx, id)
	return err
}

// Warm loads with whichever microservice it is given, to test a function of an *api package that takes one.
func Warm(ctx context.Context, svc service.Publisher) (err error) {
	_, err = NewClient(svc).Load(ctx, "warm")
	return err
}

// LoadElsewhere loads with options, and from gamma.fixture, to test a chain on the client in a method written by hand.
func (_c Client) LoadElsewhere(ctx context.Context, id string) (err error) {
	_, err = _c.WithOptions(pub.Timeout(time.Second)).Load(ctx, id)
	if err != nil {
		return err
	}
	_, err = _c.ForHost("gamma.fixture").Load(ctx, id)
	return err
}

// Elsewhere returns a client of gamma.fixture, to test a method written by hand that returns a client.
func (_c Client) Elsewhere() Client {
	return _c.ForHost("gamma.fixture")
}

// LoadKept loads with a client that it keeps in a variable, which the scanner cannot read.
func (_c Client) LoadKept(ctx context.Context, id string) (err error) {
	client := _c.ForHost("gamma.fixture")
	_, err = client.Load(ctx, id)
	return err
}

// MintTwice mints twice with the endpoint of the client on the trust root port.
func (_c Client) MintTwice(ctx context.Context) (err error) {
	_, err = _c.Mint(ctx, nil)
	if err != nil {
		return err
	}
	_, err = _c.Mint(ctx, nil)
	return err
}

// Escalate calls the trust root port of another microservice with the microservice of the client.
func (_c Client) Escalate(ctx context.Context) (err error) {
	_, err = _c.svc.Request(ctx, pub.POST("https://beta.fixture:666/mint"))
	return err
}

// LoadMany loads through a function that it gives the client to.
func (_c Client) LoadMany(ctx context.Context, ids []string) (err error) {
	return loadAll(ctx, _c, ids)
}

func loadAll(ctx context.Context, c Client, ids []string) (err error) {
	_, err = c.Load(ctx, ids[0])
	return err
}

// LoadLater loads through a method value.
func (_c Client) LoadLater(ctx context.Context, id string) (err error) {
	load := _c.Load
	_, err = load(ctx, id)
	return err
}
