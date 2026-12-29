package banksupport

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/coreservices/bearertoken"
	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/coreservices/llm"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/exampleservices/banksupport/banksupportapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *regexp.Regexp
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ httpx.BodyReader
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ = banksupportapi.Hostname
)

// customerToken mints an access token identifying a demo customer, for calling the gated endpoints.
func customerToken(t *testing.T, ctx context.Context, tester *connector.Connector, username string) string {
	actor := banksupportapi.Actor{Subject: username, Roles: []string{"customer"}}
	token, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
	testarossa.For(t).NoError(err)
	return token
}

func TestBankSupport_Balance(t *testing.T) { // MARKER: Balance
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)

	app := application.New()
	app.Add(
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("returns_balance", func(t *testing.T) {
		assert := testarossa.For(t)

		balanceCents, holder, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "alice"))).Balance(ctx)
		assert.Expect(
			err, nil,
			holder, "Alice Anderson",
		)
		assert.NotEqual(balanceCents, 0)
	})

	t.Run("denied_without_customer_claim", func(t *testing.T) {
		assert := testarossa.For(t)

		_, _, err := client.Balance(ctx)
		assert.Error(err)
	})
}

func TestBankSupport_Transactions(t *testing.T) { // MARKER: Transactions
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)

	app := application.New()
	app.Add(
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("returns_seeded_history", func(t *testing.T) {
		assert := testarossa.For(t)

		txns, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "bob"))).Transactions(ctx, "", "")
		assert.NoError(err)
		assert.True(len(txns) > 0)
		// Every row carries a category and a date, so the model can group and sum.
		for _, txn := range txns {
			assert.NotEqual(txn.Category, "")
			assert.NotEqual(txn.Date, "")
		}
	})
}

func TestBankSupport_Support(t *testing.T) { // MARKER: Support
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	exec := banksupportapi.NewExecutor(tester)

	// Mock the chat loop so the workflow runs without a provider key; return a structured JSON verdict.
	llmMock := llm.NewMock()
	llmMock.MockChatLoop(func(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, err error) {
		reply := "```json\n{\"advice\": \"Your balance is healthy.\", \"blockCard\": false, \"risk\": 2}\n```"
		itemsOut = append(items, llmapi.NewMessage("assistant", reply).AsItem())
		return itemsOut, llmapi.Usage{}, nil
	})

	app := application.New()
	app.Add(
		foreman.NewService(),
		llmMock,
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("parses_structured_verdict", func(t *testing.T) {
		assert := testarossa.For(t)

		advice, blockCard, risk, status, err := exec.Support(ctx, "What is my balance?")
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			advice, "Your balance is healthy.",
			blockCard, false,
			risk, 2,
		)
	})
}

func TestBankSupport_ParseVerdict(t *testing.T) {
	t.Parallel()

	t.Run("fenced_json", func(t *testing.T) {
		assert := testarossa.For(t)
		out := parseVerdict("```json\n{\"advice\":\"ok\",\"blockCard\":true,\"risk\":9}\n```")
		assert.Expect(
			out.Advice, "ok",
			out.BlockCard, true,
			out.Risk, 9,
		)
	})

	t.Run("risk_clamped", func(t *testing.T) {
		assert := testarossa.For(t)
		out := parseVerdict("{\"advice\":\"ok\",\"risk\":42}")
		assert.Equal(out.Risk, 10)
	})

	t.Run("non_json_falls_back_to_advice", func(t *testing.T) {
		assert := testarossa.For(t)
		out := parseVerdict("Sorry, I could not help.")
		assert.Expect(
			out.Advice, "Sorry, I could not help.",
			out.Risk, 0,
		)
	})
}

func TestBankSupport_Login(t *testing.T) { // MARKER: Login
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("form", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Login(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.HTMLMatch(body, `FORM[method="POST"]`, "")
			assert.HTMLMatch(body, `INPUT[type="text"][name="u"]`, "")
		}
	})

	t.Run("customer", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Login(ctx, "POST", "", url.Values{"u": {"Alice"}, "p": {"password"}, "l": {"1"}})
		// On a 303 the browser does not send the form to the next page, as it would on a 307
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusSeeOther) {
			assert.True(strings.HasSuffix(res.Header.Get("Location"), "/demo"), res.Header.Get("Location"))
			assert.True(strings.HasPrefix(res.Header.Get("Set-Cookie"), "Authorization=ey"))
			assert.Contains(res.Header.Get("Set-Cookie"), "; SameSite=Lax")
		}
	})

	t.Run("not_a_customer", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Login(ctx, "POST", "", url.Values{"u": {"mallory"}, "p": {"password"}, "l": {"1"}})
		if assert.NoError(err) {
			assert.Expect(
				res.StatusCode, http.StatusOK,
				res.Header.Get("Set-Cookie"), "",
			)
		}
	})
}

// TestBankSupport_TokenCookie checks that the cookie is kept to HTTPS in the deployments that are served over it.
func TestBankSupport_TokenCookie(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for deployment, secure := range map[string]bool{
		connector.LOCAL:   false,
		connector.TESTING: false,
		connector.LAB:     true,
		connector.PROD:    true,
	} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		cookie := svc.tokenCookie("token", 60)
		assert.Expect(
			cookie.Secure, secure,
			cookie.HttpOnly, true,
			cookie.SameSite, http.SameSiteLaxMode,
		)
	}
}

func TestBankSupport_Logout(t *testing.T) { // MARKER: Logout
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("clears_cookie", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Logout(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusSeeOther) {
			assert.True(strings.HasSuffix(res.Header.Get("Location"), "/login"), res.Header.Get("Location"))
			assert.Contains(res.Header.Get("Set-Cookie"), "Authorization=; Path=/; Max-Age=0;")
		}
	})
}

func TestBankSupport_Demo(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("console_of_customer", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "bob"))).Demo(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.HTMLMatch(body, "H1", "^Hello, Bob Baker$")
			assert.HTMLMatch(body, "SPAN.balance", `^\$-`) // Overdrawn
		}
	})

	t.Run("denied_without_customer_claim", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Demo(ctx, "GET", "", nil)
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("without_foreman", func(t *testing.T) {
		assert := testarossa.For(t)

		// The failure is an error of the endpoint, not a page
		_, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "bob"))).Demo(ctx, "POST", "", url.Values{"query": {"hi"}})
		assert.Error(err)
	})
}

func TestBankSupport_RunSupport(t *testing.T) { // MARKER: RunSupport
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := banksupportapi.NewExecutor(tester)

	// The LLM ends the conversation without an answer
	llmMock := llm.NewMock()
	llmMock.MockChatLoop(func(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, err error) {
		return items, llmapi.Usage{}, nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		foreman.NewService(),
		llmMock,
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_answer_fails", func(t *testing.T) {
		assert := testarossa.For(t)

		_, _, _, status, err := exec.Support(ctx, "What is my balance?")
		assert.Expect(
			err, nil,
			status, workflow.StatusFailed,
		)
	})
}

func TestBankSupport_DemoStatus(t *testing.T) { // MARKER: DemoStatus
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := banksupportapi.NewClient(tester)
	llmMock := llm.NewMock()
	llmMock.MockChatLoop(func(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, err error) {
		itemsOut = append(items, llmapi.NewMessage("assistant", "{\"advice\":\"All good.\",\"blockCard\":false,\"risk\":1}").AsItem())
		return itemsOut, llmapi.Usage{}, nil
	})

	app := application.New()
	app.Add(
		accesstoken.NewService(),
		bearertoken.NewService(),
		foreman.NewService(),
		llmMock,
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("returns_completed_verdict", func(t *testing.T) {
		assert := testarossa.For(t)

		// Launch the workflow from the page, then long-poll it to completion through DemoStatus
		flowKey := askDemo(t, client.WithOptions(pub.Token(customerToken(t, ctx, tester, "alice"))), "hi")

		status, advice, blockCard, risk, errorMsg, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "alice"))).DemoStatus(ctx, flowKey)
		assert.Expect(
			err, nil,
			status, "completed",
			advice, "All good.",
			blockCard, false,
			risk, 1,
			errorMsg, "",
		)
	})

	t.Run("flow_of_another_customer", func(t *testing.T) {
		assert := testarossa.For(t)

		flowKey := askDemo(t, client.WithOptions(pub.Token(customerToken(t, ctx, tester, "alice"))), "hi")
		_, advice, _, _, _, err := client.WithOptions(pub.Token(customerToken(t, ctx, tester, "bob"))).DemoStatus(ctx, flowKey)
		assert.Expect(
			errors.StatusCode(err), http.StatusNotFound,
			advice, "",
		)
	})

	t.Run("denied_without_customer_claim", func(t *testing.T) {
		assert := testarossa.For(t)

		_, _, _, _, _, err := client.DemoStatus(ctx, "whatever")
		assert.Error(err)
	})
}

var pollStatusCall = regexp.MustCompile(`pollStatus\("([^"]+)"\)`)

// askDemo asks a question on the demo page and returns the key of the flow that the page polls.
func askDemo(t *testing.T, client banksupportapi.Client, query string) (flowKey string) {
	assert := testarossa.For(t)
	res, err := client.Demo(t.Context(), "POST", "", url.Values{"query": {query}})
	if !assert.NoError(err) {
		return ""
	}
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	match := pollStatusCall.FindSubmatch(body)
	if !assert.NotNil(match) {
		return ""
	}
	return string(match[1])
}

// TestBankSupport_FailureMessage checks that only a developer sees why a flow failed.
func TestBankSupport_FailureMessage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	outcome := &workflow.FlowOutcome{
		Status: workflow.StatusFailed,
		Error:  "the cause",
	}
	for deployment, expected := range map[string]string{
		connector.LOCAL:   "the cause",
		connector.TESTING: "the cause",
		connector.LAB:     "",
		connector.PROD:    "",
	} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		assert.Equal(expected, svc.failureMessage(outcome))
	}
}
