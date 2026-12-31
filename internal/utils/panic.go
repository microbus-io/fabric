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

package utils

import (
	"reflect"
	"runtime"
	"strings"
)

// IsNil reports whether x is nil or holds a nil value, such as a nil pointer, map or slice, which a comparison with nil
// does not catch once x is held in an interface.
func IsNil(x any) bool {
	if x == nil {
		return true
	}
	v := reflect.ValueOf(x)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface, reflect.UnsafePointer:
		return v.IsNil()
	}
	return false
}

// Testing reports whether a test or a benchmark is on the call stack of the caller, and if so, the full name of the test
// function, including its package path. It does not detect a test from a goroutine that the test launched, nor from
// TestMain. The name is empty in a fuzz test or an example.
func Testing() (testFuncName string, underTest bool) {
	for lvl := 1; true; lvl++ {
		pc, _, _, ok := runtime.Caller(lvl)
		if !ok {
			break
		}
		runtimeFunc := runtime.FuncForPC(pc)
		funcName := runtimeFunc.Name()
		if strings.HasPrefix(funcName, "testing.") {
			// testing.tRunner is the test runner
			// testing.(*B).runN is the benchmark runner
			return testFuncName, true
		} else if strings.Contains(funcName, ".Test") || strings.Contains(funcName, ".Benchmark") {
			// Pick the top-most testing function
			if strings.Contains(funcName, ".func") {
				funcName = strings.TrimRight(funcName, "0123456789")
				funcName = strings.TrimSuffix(funcName, ".func")
			}
			testFuncName = funcName
		}
	}
	return "", false
}
