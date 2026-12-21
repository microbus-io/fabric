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

package creditflowapi

// Applicant contains the input data for a credit application.
type Applicant struct {
	ApplicantName string   `json:"applicantName,omitzero"`
	SSN           string   `json:"ssn,omitzero" jsonschema_description:"SSN is the Social Security number, as 123-45-6789"`
	Address       string   `json:"address,omitzero"`
	Phone         string   `json:"phone,omitzero" jsonschema_description:"Phone is the phone number, as 555-123-4567 or (555) 123-4567"`
	Employers     []string `json:"employers,omitzero"`
	CreditScore   int      `json:"creditScore,omitzero"`
}
