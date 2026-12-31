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

import (
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "creditflow.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "CreditFlow"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 15

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `CreditFlow decides on applications for credit with an agentic workflow, to demonstrate what workflows can do.`

// Demo serves a page with an application form. Submitting the form runs the CreditApproval workflow and shows its steps.
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "ANY", Route: "/demo",
}

// SubmitCreditApplication is the first task of the CreditApproval workflow. It copies each detail of the applicant to a
// state field of its own, for the tasks that follow.
var SubmitCreditApplication = define.Task{ // MARKER: SubmitCreditApplication
	Name: "SubmitCreditApplication",
	Host: Hostname, Method: "POST", Route: ":428/submit-credit-application",
	In: SubmitCreditApplicationIn{}, Out: SubmitCreditApplicationOut{},
}

// SubmitCreditApplicationIn are the input arguments of SubmitCreditApplication.
type SubmitCreditApplicationIn struct { // MARKER: SubmitCreditApplication
	Applicant Applicant `json:"applicant,omitzero"`
}

// SubmitCreditApplicationOut are the output arguments of SubmitCreditApplication.
type SubmitCreditApplicationOut struct { // MARKER: SubmitCreditApplication
	ApplicantName string   `json:"applicantName"`
	SSN           string   `json:"ssn"`
	Address       string   `json:"address"`
	Phone         string   `json:"phone"`
	Employers     []string `json:"employers"`
	CreditScore   int      `json:"creditScore"`
}

// VerifyCredit verifies that the credit score of the applicant is at least 550.
var VerifyCredit = define.Task{ // MARKER: VerifyCredit
	Name: "VerifyCredit",
	Host: Hostname, Method: "POST", Route: ":428/verify-credit",
	In: VerifyCreditIn{}, Out: VerifyCreditOut{},
}

// VerifyCreditIn are the input arguments of VerifyCredit.
type VerifyCreditIn struct { // MARKER: VerifyCredit
	CreditScore int `json:"creditScore,omitzero"`
}

// VerifyCreditOut are the output arguments of VerifyCredit.
type VerifyCreditOut struct { // MARKER: VerifyCredit
	CreditVerified bool `json:"creditVerified"`
}

// VerifyEmployment verifies one employer of the applicant, and runs once for each. It returns 1 if the name of the
// applicant or of the employer is missing, and 0 if not. The workflow adds up the failures.
var VerifyEmployment = define.Task{ // MARKER: VerifyEmployment
	Name: "VerifyEmployment",
	Host: Hostname, Method: "POST", Route: ":428/verify-employment",
	In: VerifyEmploymentIn{}, Out: VerifyEmploymentOut{},
}

// VerifyEmploymentIn are the input arguments of VerifyEmployment.
type VerifyEmploymentIn struct { // MARKER: VerifyEmployment
	ApplicantName string `json:"applicantName,omitzero"`
	EmployerName  string `json:"employerName,omitzero"`
}

// VerifyEmploymentOut are the output arguments of VerifyEmployment.
type VerifyEmploymentOut struct { // MARKER: VerifyEmployment
	EmploymentFailuresOut int `json:"employmentFailures"`
}

// InitIdentityVerification is the first task of the IdentityVerification workflow. It does nothing itself: the
// verifications that run in parallel need a task to start from.
var InitIdentityVerification = define.Task{ // MARKER: InitIdentityVerification
	Name: "InitIdentityVerification",
	Host: Hostname, Method: "POST", Route: ":428/init-identity-verification",
	In: InitIdentityVerificationIn{}, Out: InitIdentityVerificationOut{},
}

// InitIdentityVerificationIn are the input arguments of InitIdentityVerification.
type InitIdentityVerificationIn struct { // MARKER: InitIdentityVerification
	ApplicantName string `json:"applicantName,omitzero"`
	SSN           string `json:"ssn,omitzero"`
	Address       string `json:"address,omitzero"`
	Phone         string `json:"phone,omitzero"`
}

// InitIdentityVerificationOut are the output arguments of InitIdentityVerification.
type InitIdentityVerificationOut struct { // MARKER: InitIdentityVerification
}

// VerifySSN verifies that the Social Security number has the form 123-45-6789 and does not end with 0000.
var VerifySSN = define.Task{ // MARKER: VerifySSN
	Name: "VerifySSN",
	Host: Hostname, Method: "POST", Route: ":428/verify-ssn",
	In: VerifySSNIn{}, Out: VerifySSNOut{},
}

// VerifySSNIn are the input arguments of VerifySSN.
type VerifySSNIn struct { // MARKER: VerifySSN
	SSN string `json:"ssn,omitzero"`
}

// VerifySSNOut are the output arguments of VerifySSN.
type VerifySSNOut struct { // MARKER: VerifySSN
	SsnVerified bool `json:"ssnVerified"`
}

// VerifyAddress verifies the address of the applicant. To simulate a failure, give an address that contains Nowhere, or none.
var VerifyAddress = define.Task{ // MARKER: VerifyAddress
	Name: "VerifyAddress",
	Host: Hostname, Method: "POST", Route: ":428/verify-address",
	In: VerifyAddressIn{}, Out: VerifyAddressOut{},
}

// VerifyAddressIn are the input arguments of VerifyAddress.
type VerifyAddressIn struct { // MARKER: VerifyAddress
	Address string `json:"address,omitzero"`
}

// VerifyAddressOut are the output arguments of VerifyAddress.
type VerifyAddressOut struct { // MARKER: VerifyAddress
	AddressVerified bool `json:"addressVerified"`
}

// VerifyPhoneNumber verifies that the phone number has the form 555-123-4567 or (555) 123-4567.
var VerifyPhoneNumber = define.Task{ // MARKER: VerifyPhoneNumber
	Name: "VerifyPhoneNumber",
	Host: Hostname, Method: "POST", Route: ":428/verify-phone-number",
	TimeBudget: "1s",
	In:         VerifyPhoneNumberIn{}, Out: VerifyPhoneNumberOut{},
}

// VerifyPhoneNumberIn are the input arguments of VerifyPhoneNumber.
type VerifyPhoneNumberIn struct { // MARKER: VerifyPhoneNumber
	Phone string `json:"phone,omitzero"`
}

// VerifyPhoneNumberOut are the output arguments of VerifyPhoneNumber.
type VerifyPhoneNumberOut struct { // MARKER: VerifyPhoneNumber
	PhoneVerified bool `json:"phoneVerified"`
}

// IdentityDecision verifies the identity of the applicant if the SSN, the address and the phone number were all verified.
var IdentityDecision = define.Task{ // MARKER: IdentityDecision
	Name: "IdentityDecision",
	Host: Hostname, Method: "POST", Route: ":428/identity-decision",
	In: IdentityDecisionIn{}, Out: IdentityDecisionOut{},
}

// IdentityDecisionIn are the input arguments of IdentityDecision.
type IdentityDecisionIn struct { // MARKER: IdentityDecision
	SsnVerified     bool `json:"ssnVerified,omitzero"`
	AddressVerified bool `json:"addressVerified,omitzero"`
	PhoneVerified   bool `json:"phoneVerified,omitzero"`
}

// IdentityDecisionOut are the output arguments of IdentityDecision.
type IdentityDecisionOut struct { // MARKER: IdentityDecision
	IdentityVerified bool `json:"identityVerified"`
}

// RunIdentityVerification runs the IdentityVerification workflow as a subgraph, and returns its result.
var RunIdentityVerification = define.Task{ // MARKER: RunIdentityVerification
	Name: "RunIdentityVerification",
	Host: Hostname, Method: "POST", Route: ":428/run-identity-verification",
	In: RunIdentityVerificationIn{}, Out: RunIdentityVerificationOut{},
}

// RunIdentityVerificationIn are the input arguments of RunIdentityVerification.
type RunIdentityVerificationIn struct { // MARKER: RunIdentityVerification
	ApplicantName string `json:"applicantName,omitzero"`
	SSN           string `json:"ssn,omitzero"`
	Address       string `json:"address,omitzero"`
	Phone         string `json:"phone,omitzero"`
}

// RunIdentityVerificationOut are the output arguments of RunIdentityVerification.
type RunIdentityVerificationOut struct { // MARKER: RunIdentityVerification
	IdentityVerified bool `json:"identityVerified"`
}

// RequestMoreInfo stands in for asking the applicant for more information, and counts how many times that was done.
var RequestMoreInfo = define.Task{ // MARKER: RequestMoreInfo
	Name: "RequestMoreInfo",
	Host: Hostname, Method: "POST", Route: ":428/request-more-info",
	In: RequestMoreInfoIn{}, Out: RequestMoreInfoOut{},
}

// RequestMoreInfoIn are the input arguments of RequestMoreInfo.
type RequestMoreInfoIn struct { // MARKER: RequestMoreInfo
	ReviewAttempts int `json:"reviewAttempts,omitzero"`
}

// RequestMoreInfoOut are the output arguments of RequestMoreInfo.
type RequestMoreInfoOut struct { // MARKER: RequestMoreInfo
	ReviewAttemptsOut int `json:"reviewAttempts"`
}

/*
ReviewCredit reviews the credit score of the applicant. It rejects credit that was not verified, because the score is below
550 or its check failed, and approves a score of 580 or more. For a score between the two, it requests more information
twice, and then approves.
*/
var ReviewCredit = define.Task{ // MARKER: ReviewCredit
	Name: "ReviewCredit",
	Host: Hostname, Method: "POST", Route: ":428/review-credit",
	In: ReviewCreditIn{}, Out: ReviewCreditOut{},
}

// ReviewCreditIn are the input arguments of ReviewCredit.
type ReviewCreditIn struct { // MARKER: ReviewCredit
	CreditScore    int  `json:"creditScore,omitzero"`
	CreditVerified bool `json:"creditVerified,omitzero"`
	ReviewAttempts int  `json:"reviewAttempts,omitzero"`
}

// ReviewCreditOut are the output arguments of ReviewCredit.
type ReviewCreditOut struct { // MARKER: ReviewCredit
	CreditVerifiedOut bool `json:"creditVerified"`
}

// HandleCreditError runs if VerifyCredit fails with an error. It treats the credit as not verified, so that the workflow
// goes on.
var HandleCreditError = define.Task{ // MARKER: HandleCreditError
	Name: "HandleCreditError",
	Host: Hostname, Method: "POST", Route: ":428/handle-credit-error",
	In: HandleCreditErrorIn{}, Out: HandleCreditErrorOut{},
}

// HandleCreditErrorIn are the input arguments of HandleCreditError.
type HandleCreditErrorIn struct { // MARKER: HandleCreditError
	OnErr *errors.TracedError `json:"onErr,omitzero"`
}

// HandleCreditErrorOut are the output arguments of HandleCreditError.
type HandleCreditErrorOut struct { // MARKER: HandleCreditError
	CreditVerified bool `json:"creditVerified"`
}

// Decision approves the application if the credit, all the employers and the identity of the applicant were verified.
var Decision = define.Task{ // MARKER: Decision
	Name: "Decision",
	Host: Hostname, Method: "POST", Route: ":428/decision",
	In: DecisionIn{}, Out: DecisionOut{},
}

// DecisionIn are the input arguments of Decision.
type DecisionIn struct { // MARKER: Decision
	CreditVerified     bool `json:"creditVerified,omitzero"`
	EmploymentFailures int  `json:"employmentFailures,omitzero"`
	IdentityVerified   bool `json:"identityVerified,omitzero"`
}

// DecisionOut are the output arguments of Decision.
type DecisionOut struct { // MARKER: Decision
	Approved bool `json:"approved"`
}

// IdentityVerification verifies the identity of a person by their SSN, address and phone number, in parallel.
var IdentityVerification = define.Workflow{ // MARKER: IdentityVerification
	Name: "IdentityVerification",
	Host: Hostname, Method: "GET", Route: ":428/identity-verification",
	In: IdentityVerificationIn{}, Out: IdentityVerificationOut{},
}

// IdentityVerificationIn are the input arguments of IdentityVerification.
type IdentityVerificationIn struct { // MARKER: IdentityVerification
	ApplicantName string `json:"applicantName,omitzero"`
	SSN           string `json:"ssn,omitzero"`
	Address       string `json:"address,omitzero"`
	Phone         string `json:"phone,omitzero"`
}

// IdentityVerificationOut are the output arguments of IdentityVerification.
type IdentityVerificationOut struct { // MARKER: IdentityVerification
	IdentityVerified bool `json:"identityVerified"`
}

// CreditApproval decides whether to approve an application for credit. It verifies the credit score, the employers and the
// identity of the applicant in parallel, reviews the credit, and approves the application if everything was verified.
var CreditApproval = define.Workflow{ // MARKER: CreditApproval
	Name: "CreditApproval",
	Host: Hostname, Method: "GET", Route: ":428/credit-approval",
	In: CreditApprovalIn{}, Out: CreditApprovalOut{},
}

// CreditApprovalIn are the input arguments of CreditApproval.
type CreditApprovalIn struct { // MARKER: CreditApproval
	Applicant Applicant `json:"applicant,omitzero"`
}

// CreditApprovalOut are the output arguments of CreditApproval.
type CreditApprovalOut struct { // MARKER: CreditApproval
	Approved           bool `json:"approved"`
	CreditVerified     bool `json:"creditVerified"`
	EmploymentFailures int  `json:"employmentFailures"`
	IdentityVerified   bool `json:"identityVerified"`
}
