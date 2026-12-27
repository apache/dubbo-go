/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package generic

import (
	"fmt"
	"reflect"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"
)

// GenericException preserves the Java exception class and message returned by
// the Hessian codec. It is an alias so errors.As works without conversion.
// For codec errors, use a *GenericException target with errors.As.
type GenericException = hessian.GenericException

// ResultDecodingError reports a failure to realize a generic result as a target
// type. Callers can distinguish local result decoding from remote business
// exceptions without parsing error messages.
type ResultDecodingError struct {
	TargetType reflect.Type
	Err        error
}

// Error describes the target type and the original decoding failure.
func (e *ResultDecodingError) Error() string {
	return fmt.Sprintf("failed to deserialize result to %s: %v", e.TargetType, e.Err)
}

// Unwrap preserves the original decoding error for errors.Is and errors.As.
func (e *ResultDecodingError) Unwrap() error {
	return e.Err
}
