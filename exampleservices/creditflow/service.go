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

package creditflow

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/pub"

	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/exampleservices/creditflow/creditflowapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ creditflowapi.Client
	_ foremanapi.Client
	_ pub.Option
	_ fmt.Stringer
	_ io.Reader
	_ strconv.NumError
)

/*
Service implements the creditflow.example microservice.

CreditFlow decides on applications for credit with an agentic workflow, to demonstrate what workflows can do.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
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
SubmitCreditApplication is the first task of the CreditApproval workflow. It copies each detail of the applicant to a
state field of its own, for the tasks that follow.
*/
func (svc *Service) SubmitCreditApplication(ctx context.Context, flow *workflow.Flow, applicant creditflowapi.Applicant) (applicantName string, ssn string, address string, phone string, employers []string, creditScore int, err error) { // MARKER: SubmitCreditApplication
	employers = applicant.Employers
	if len(employers) == 0 {
		// A forEach over no employers would verify nothing, and so find no failure
		employers = []string{""}
	}
	return applicant.ApplicantName, applicant.SSN, applicant.Address, applicant.Phone, employers, applicant.CreditScore, nil
}

/*
VerifyCredit verifies that the credit score of the applicant is at least 550.
*/
func (svc *Service) VerifyCredit(ctx context.Context, flow *workflow.Flow, creditScore int) (creditVerified bool, err error) { // MARKER: VerifyCredit
	creditVerified = creditScore >= 550
	return creditVerified, nil
}

/*
HandleCreditError runs if VerifyCredit fails with an error. It treats the credit as not verified, so that the workflow
goes on.
*/
func (svc *Service) HandleCreditError(ctx context.Context, flow *workflow.Flow, onErr *errors.TracedError) (creditVerified bool, err error) { // MARKER: HandleCreditError
	svc.LogWarn(ctx, "Credit verification failed, defaulting to not verified", "error", onErr)
	return false, nil
}

/*
VerifyEmployment verifies one employer of the applicant, and runs once for each. It returns 1 if the name of the
applicant or of the employer is missing, and 0 if not. The workflow adds up the failures.
*/
func (svc *Service) VerifyEmployment(ctx context.Context, flow *workflow.Flow, applicantName string, employerName string) (employmentFailuresOut int, err error) { // MARKER: VerifyEmployment
	if applicantName == "" || employerName == "" {
		return 1, nil
	}
	return 0, nil
}

/*
InitIdentityVerification is the first task of the IdentityVerification workflow. It does nothing itself: the
verifications that run in parallel need a task to start from.
*/
func (svc *Service) InitIdentityVerification(ctx context.Context, flow *workflow.Flow, applicantName string, ssn string, address string, phone string) (err error) { // MARKER: InitIdentityVerification
	return nil
}

/*
VerifySSN verifies that the Social Security number has the form 123-45-6789 and does not end with 0000.
*/
func (svc *Service) VerifySSN(ctx context.Context, flow *workflow.Flow, ssn string) (ssnVerified bool, err error) { // MARKER: VerifySSN
	// Verify pattern XXX-XX-XXXX and reject if last 4 digits are 0000
	matched, _ := regexp.MatchString(`^\d{3}-\d{2}-\d{4}$`, ssn)
	ssnVerified = matched && !strings.HasSuffix(ssn, "0000")
	return ssnVerified, nil
}

/*
VerifyAddress verifies the address of the applicant. To simulate a failure, give an address that contains Nowhere, or none.
*/
func (svc *Service) VerifyAddress(ctx context.Context, flow *workflow.Flow, address string) (addressVerified bool, err error) { // MARKER: VerifyAddress
	addressVerified = address != "" && !strings.Contains(address, "Nowhere")
	return addressVerified, nil
}

/*
VerifyPhoneNumber verifies that the phone number has the form 555-123-4567 or (555) 123-4567.
*/
func (svc *Service) VerifyPhoneNumber(ctx context.Context, flow *workflow.Flow, phone string) (phoneVerified bool, err error) { // MARKER: VerifyPhoneNumber
	// Verify pattern XXX-XXX-XXXX or (XXX) XXX-XXXX
	phoneVerified, _ = regexp.MatchString(`^(\d{3}-\d{3}-\d{4}|\(\d{3}\) \d{3}-\d{4})$`, phone)
	return phoneVerified, nil
}

/*
IdentityDecision verifies the identity of the applicant if the SSN, the address and the phone number were all verified.
*/
func (svc *Service) IdentityDecision(ctx context.Context, flow *workflow.Flow, ssnVerified bool, addressVerified bool, phoneVerified bool) (identityVerified bool, err error) { // MARKER: IdentityDecision
	identityVerified = ssnVerified && addressVerified && phoneVerified
	return identityVerified, nil
}

/*
RunIdentityVerification runs the IdentityVerification workflow as a subgraph, and returns its result.
*/
func (svc *Service) RunIdentityVerification(ctx context.Context, flow *workflow.Flow, applicantName string, ssn string, address string, phone string) (identityVerified bool, err error) { // MARKER: RunIdentityVerification
	var out creditflowapi.IdentityVerificationOut
	yield, err := flow.Subgraph(creditflowapi.IdentityVerification.URL(), creditflowapi.IdentityVerificationIn{
		ApplicantName: applicantName,
		SSN:           ssn,
		Address:       address,
		Phone:         phone,
	}, &out)
	if err != nil {
		return false, errors.Trace(err)
	}
	if yield {
		return false, nil
	}
	return out.IdentityVerified, nil
}

/*
IdentityVerification verifies the identity of a person by their SSN, address and phone number, in parallel.
*/
func (svc *Service) IdentityVerification(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: IdentityVerification
	graph = workflow.NewGraph("IdentityVerification")
	graph.SetURL("InitIdentityVerification", creditflowapi.InitIdentityVerification.URL())
	graph.SetURL("VerifySSN", creditflowapi.VerifySSN.URL())
	graph.SetURL("VerifyAddress", creditflowapi.VerifyAddress.URL())
	graph.SetURL("VerifyPhoneNumber", creditflowapi.VerifyPhoneNumber.URL())
	graph.SetURL("IdentityDecision", creditflowapi.IdentityDecision.URL())
	graph.SetFanIn("IdentityDecision")
	// Init fans out to SSN, address, and phone verification
	graph.AddTransition("InitIdentityVerification", "VerifySSN")
	graph.AddTransition("InitIdentityVerification", "VerifyAddress")
	graph.AddTransition("InitIdentityVerification", "VerifyPhoneNumber")
	// All verifications fan in to the identity decision
	graph.AddTransition("VerifySSN", "IdentityDecision")
	graph.AddTransition("VerifyAddress", "IdentityDecision")
	graph.AddTransition("VerifyPhoneNumber", "IdentityDecision")
	// Decision terminates the subgraph
	graph.AddTransition("IdentityDecision", workflow.End)
	return graph, nil
}

/*
RequestMoreInfo stands in for asking the applicant for more information, and counts how many times that was done.
*/
func (svc *Service) RequestMoreInfo(ctx context.Context, flow *workflow.Flow, reviewAttempts int) (reviewAttemptsOut int, err error) { // MARKER: RequestMoreInfo
	return reviewAttempts + 1, nil
}

/*
ReviewCredit reviews the credit score of the applicant. It rejects credit that was not verified, because the score is below
550 or its check failed, and approves a score of 580 or more. For a score between the two, it requests more information
twice, and then approves.
*/
func (svc *Service) ReviewCredit(ctx context.Context, flow *workflow.Flow, creditScore int, creditVerified bool, reviewAttempts int) (creditVerifiedOut bool, err error) { // MARKER: ReviewCredit
	// Reject credit that was not verified
	if !creditVerified {
		return false, nil
	}
	// Very borderline scores (550-579): request more info up to 2 times before approving
	if creditScore < 580 && reviewAttempts < 2 {
		flow.Goto("RequestMoreInfo")
	}
	return true, nil
}

/*
Decision approves the application if the credit, all the employers and the identity of the applicant were verified.
*/
func (svc *Service) Decision(ctx context.Context, flow *workflow.Flow, creditVerified bool, employmentFailures int, identityVerified bool) (approved bool, err error) { // MARKER: Decision
	approved = creditVerified && employmentFailures == 0 && identityVerified
	return approved, nil
}

// demoStep holds the data for a single step row in the demo template.
type demoStep struct {
	StepKey  string
	TaskName string
	Status   string
	Changes  string
	Indent   bool
}

// flattenSteps flattens the step history into a list of demoStep structs, indenting subgraph steps.
func flattenSteps(steps []foremanapi.FlowStep, indent bool) []demoStep {
	var result []demoStep
	for _, s := range steps {
		taskName := s.TaskName
		if i := strings.LastIndex(taskName, "/"); i >= 0 {
			taskName = taskName[i+1:]
		}
		result = append(result, demoStep{
			StepKey:  s.StepKey,
			TaskName: taskName,
			Status:   s.Status,
			Indent:   indent,
		})
		if len(s.SubHistory) > 0 {
			result = append(result, flattenSteps(s.SubHistory, true)...)
		}
	}
	return result
}

// loadChanges fills in what each step changed in the state of the flow, which its history leaves out.
func (svc *Service) loadChanges(ctx context.Context, steps []demoStep) (err error) {
	var jobs []func(ctx context.Context) (err error)
	for i := range steps {
		jobs = append(jobs, func(ctx context.Context) (err error) {
			step, err := foremanapi.NewClient(svc).Step(ctx, steps[i].StepKey)
			if err != nil {
				return errors.Trace(err)
			}
			if step.Changes.Len() == 0 {
				return nil
			}
			changes, err := json.Marshal(step.Changes, json.Deterministic(true))
			if err != nil {
				return errors.Trace(err)
			}
			steps[i].Changes = string(changes)
			return nil
		})
	}
	return svc.Parallel(ctx, jobs...)
}

// demoResult holds the result of running the credit approval workflow.
type demoResult struct {
	status  string
	out     creditflowapi.CreditApprovalOut
	steps   []demoStep
	mermaid string
}

// runWorkflow creates-and-runs, awaits, and fetches the history of a credit approval workflow.
func (svc *Service) runWorkflow(ctx context.Context, initialState creditflowapi.CreditApprovalIn) (result demoResult, err error) {
	flowKey, err := foremanapi.NewClient(svc).Create(ctx, creditflowapi.CreditApproval.URL(), initialState, nil)
	if err != nil {
		return result, errors.Trace(err)
	}
	outcome, err := foremanapi.NewClient(svc).AwaitAndParse(ctx, flowKey, &result.out)
	if err != nil {
		return result, errors.Trace(err)
	}
	result.status = outcome.Status

	// The demo shows the outcome also without the history, or without the changes of its steps
	steps, err := foremanapi.NewClient(svc).History(ctx, flowKey)
	if err == nil {
		result.steps = flattenSteps(steps, false)
		result.mermaid = workflow.NewFlowRenderer(steps).Render()
		err = svc.loadChanges(ctx, result.steps)
	}
	if err != nil {
		svc.LogWarn(ctx, "Loading flow history",
			"flow", flowKey,
			"error", err,
		)
	}
	return result, nil
}

/*
Demo serves a page with an application form. Submitting the form runs the CreditApproval workflow and shows its steps.
*/
func (svc *Service) Demo(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Demo
	ctx := r.Context()
	err = r.ParseForm()
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}

	data := struct {
		Name               string
		SSN                string
		Address            string
		Phone              string
		Employers          string
		Score              string
		Submitted          bool
		Status             string
		Approved           bool
		CreditVerified     bool
		IdentityVerified   bool
		EmploymentFailures int
		Steps              []demoStep
		MermaidDiagram     string
	}{
		Name:      r.FormValue("name"),
		SSN:       r.FormValue("ssn"),
		Address:   r.FormValue("address"),
		Phone:     r.FormValue("phone"),
		Employers: r.FormValue("employers"),
		Score:     r.FormValue("score"),
	}

	// Default values for GET with no params
	if r.Method == "GET" && data.Name == "" {
		data.Name = "Alice"
		data.SSN = "123-45-6789"
		data.Address = "123 Main St"
		data.Phone = "555-123-4567"
		data.Employers = "Acme Corp"
		data.Score = "750"
	}

	if r.Method == "POST" {
		data.Submitted = true

		// Build the applicant from form fields
		score, err := strconv.Atoi(data.Score)
		if err != nil {
			return errors.New("the credit score must be a whole number", http.StatusBadRequest)
		}
		var employers []string
		for _, e := range strings.Split(data.Employers, ",") {
			e = strings.TrimSpace(e)
			if e != "" {
				employers = append(employers, e)
			}
		}
		applicant := creditflowapi.Applicant{
			ApplicantName: data.Name,
			SSN:           data.SSN,
			Address:       data.Address,
			Phone:         data.Phone,
			Employers:     employers,
			CreditScore:   score,
		}

		// Create, start, await, and fetch history
		initialState := creditflowapi.CreditApprovalIn{
			Applicant: applicant,
		}
		result, err := svc.runWorkflow(ctx, initialState)
		if err != nil {
			return errors.Trace(err)
		}
		data.Status = result.status
		data.Approved = result.out.Approved
		data.CreditVerified = result.out.CreditVerified
		data.IdentityVerified = result.out.IdentityVerified
		data.EmploymentFailures = result.out.EmploymentFailures
		data.Steps = result.steps
		data.MermaidDiagram = result.mermaid
	}

	w.Header().Set("Content-Type", "text/html")
	err = svc.WriteResTemplate(w, "demo.html", data)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
CreditApproval decides whether to approve an application for credit. It verifies the credit score, the employers and the
identity of the applicant in parallel, reviews the credit, and approves the application if everything was verified.
*/
func (svc *Service) CreditApproval(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: CreditApproval
	graph = workflow.NewGraph("CreditApproval")
	graph.SetURL("SubmitCreditApplication", creditflowapi.SubmitCreditApplication.URL())
	graph.SetURL("VerifyCredit", creditflowapi.VerifyCredit.URL())
	graph.SetURL("VerifyEmployment", creditflowapi.VerifyEmployment.URL())
	graph.SetURL("IdentityVerification", creditflowapi.RunIdentityVerification.URL())
	graph.SetURL("HandleCreditError", creditflowapi.HandleCreditError.URL())
	// ReviewJoin and ReviewCredit are two nodes that run the same task. ReviewJoin is the fan-in of the verifications, and
	// ReviewCredit is the node to which RequestMoreInfo loops back. The loop cannot return to the fan-in, which waits for
	// the parallel branches to arrive
	graph.SetURL("ReviewJoin", creditflowapi.ReviewCredit.URL())
	graph.SetURL("ReviewCredit", creditflowapi.ReviewCredit.URL())
	graph.SetURL("RequestMoreInfo", creditflowapi.RequestMoreInfo.URL())
	graph.SetURL("Decision", creditflowapi.Decision.URL())
	graph.SetFanIn("ReviewJoin")
	graph.SetReducer("employmentFailures", workflow.ReducerAdd)
	// Submit fans out to credit verification, identity verification (subgraph), and forEach employer verification
	graph.AddTransition("SubmitCreditApplication", "VerifyCredit")
	// If credit verification fails with an error, route to the error handler instead of failing the flow
	graph.AddTransitionOnError("VerifyCredit", "HandleCreditError")
	graph.AddTransition("HandleCreditError", "ReviewJoin")
	graph.AddTransitionForEach("SubmitCreditApplication", "VerifyEmployment", "employers", "employerName")
	graph.AddTransition("SubmitCreditApplication", "IdentityVerification")
	// All verifications fan in to ReviewJoin, where the reducer set above adds up the employment failures
	graph.AddTransition("VerifyCredit", "ReviewJoin")
	graph.AddTransition("VerifyEmployment", "ReviewJoin")
	graph.AddTransition("IdentityVerification", "ReviewJoin")
	// The task goes to RequestMoreInfo for a borderline score, and otherwise on to the next node
	graph.AddTransitionGoto("ReviewJoin", "RequestMoreInfo")
	graph.AddTransition("ReviewJoin", "ReviewCredit")
	// RequestMoreInfo loops back to ReviewCredit, and not to ReviewJoin
	graph.AddTransitionGoto("ReviewCredit", "RequestMoreInfo")
	graph.AddTransition("RequestMoreInfo", "ReviewCredit")
	// Review feeds into decision
	graph.AddTransition("ReviewCredit", "Decision")
	// Decision terminates the workflow
	graph.AddTransition("Decision", workflow.End)
	return graph, nil
}
