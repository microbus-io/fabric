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

package calculator

import (
	"context"
	"math"
	"net/http"
	"sync/atomic"

	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/exampleservices/calculator/calculatorapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ calculatorapi.Client
)

/*
Service implements the calculator.example microservice.

The Calculator microservice performs simple mathematical operations.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	sumAdd      atomic.Int64
	sumSubtract atomic.Int64
	sumMultiply atomic.Int64
	sumDivide   atomic.Int64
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
Arithmetic adds, subtracts, multiplies or divides two integers. The result of a division is an integer too, without the
fraction, so 7 / 2 is 3. Dividing by zero is an error, and so is an operator other than + - * /.
*/
func (svc *Service) Arithmetic(ctx context.Context, x int, op string, y int) (xEcho int, opEcho string, yEcho int, result int, err error) { // MARKER: Arithmetic
	if op == " " {
		op = "+" // A + in the query of a URL is read as a space
	}
	// Perform the arithmetic operation
	switch op {
	case "+":
		result = x + y
		svc.sumAdd.Add(int64(result))
	case "-":
		result = x - y
		svc.sumSubtract.Add(int64(result))
	case "*":
		result = x * y
		svc.sumMultiply.Add(int64(result))
	case "/":
		result = x / y // Dividing by zero panics, which the framework turns into a 500 error
		svc.sumDivide.Add(int64(result))
	default:
		return x, op, y, result, errors.New("invalid operator '%s'", op, http.StatusBadRequest)
	}
	svc.IncrementUsedOperators(ctx, 1, op)
	return x, op, y, result, nil
}

/*
Square returns the square of the integer x.
*/
func (svc *Service) Square(ctx context.Context, x int) (xEcho int, result int, err error) { // MARKER: Square
	svc.IncrementUsedOperators(ctx, 1, "^2")
	return x, x * x, nil
}

/*
Distance calculates the length of the straight line between two points.
*/
func (svc *Service) Distance(ctx context.Context, p1 calculatorapi.Point, p2 calculatorapi.Point) (d float64, err error) { // MARKER: Distance
	dx := p1.X - p2.X
	dy := p1.Y - p2.Y
	return math.Sqrt(dx*dx + dy*dy), nil
}

/*
OnObserveSumOperations emits the observed value of the SumOperations metric.

SumOperations is the running sum of the results of Arithmetic, by operator.
*/
func (svc *Service) OnObserveSumOperations(ctx context.Context) (err error) { // MARKER: SumOperations
	svc.RecordSumOperations(ctx, int(svc.sumAdd.Load()), "+")
	svc.RecordSumOperations(ctx, int(svc.sumSubtract.Load()), "-")
	svc.RecordSumOperations(ctx, int(svc.sumMultiply.Load()), "*")
	svc.RecordSumOperations(ctx, int(svc.sumDivide.Load()), "/")
	return nil
}
