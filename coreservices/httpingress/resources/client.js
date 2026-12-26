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

/*
Lets the microservices of a Microbus application call a page over a WebSocket.

	import { connect, HTTPError } from "/sockets/client.js"

	const client = connect("https://chatroom.example/connect", {
		functions: {
			"/message": async ({ id, user, text }, { signal }) => {
				showMessage(id, user, text)
				return { seen: !document.hidden }
			},
		},
		onConnected: ({ address }) => joinRoom(address, room),
		onDisconnected: () => showOffline(),
		onClosed: ({ status, message }) => location.assign("/login"),
	})

The page makes its own calls with fetch, such as the one that joins the room. It passes the address of its connection to an endpoint
that is to label it, and client.key to one that is to reach the page.
*/

const protocol = "microbus.v1"
const chunkBytes = 64 * 1024 // Body bytes per message
const retryMin = 1_000
const retryMax = 30_000
const dialTimeout = 10_000 // To have a connection allocated, and again to open it
const claimedMax = 1_000 // IDs of requests, about 100 KB

// The ingress that served this file, with the prefix of its path, if it has one
const ingress = import.meta.url.replace(/sockets\/client\.js.*$/, "")

const encoder = new TextEncoder()
const decoder = new TextDecoder()

/** An error that a function throws to reply with a status of its own. */
export class HTTPError extends Error {
	/**
	 * @param {string} message
	 * @param {number} [statusCode]
	 * @param {object} [properties] What else the caller is to know, by name, in JSON. An external client of the caller is shown those
	 * alone whose names end with a bang, without it.
	 */
	constructor(message, statusCode = 500, properties = {}) {
		super(message)
		this.name = "HTTPError"
		this.statusCode = statusCode
		this.properties = properties
		JSON.stringify(properties) // Fails here, rather than as it is sent
	}
}

/**
 * Connects the page to a microservice, and stays connected until it is refused or closed. It returns at once.
 *
 * @param {string} url The function that accepts the page, as https://<hostname>/<path>, on the ingress that served this file.
 * It takes the clientKey of the page beside connArgs, and returns the allocation that it gets from the ingress.
 * @param {object} [options]
 * @param {object|function(): object} [options.connArgs] What else the function at the URL needs to tell whether the page may
 * connect. A function is called for every new connection, also the one that replaces another about once an hour.
 * @param {object|function(): (object|Promise<object>)} [options.connHeaders] Headers for the call to the function at the URL, such as
 * the Authorization of a page that holds its token in script, and not in a cookie. A function is called for every new connection. If it
 * fails, the client tries again after a while.
 * @param {Object<string, function(object, {signal: AbortSignal}): (object|Promise<object>|void)>} [options.functions]
 * What the page serves, by path. A function gets the arguments of the call, and a signal that fires when its time budget
 * runs out. It returns the results, of which httpStatusCode sets the status, and httpResponseBody is all of the body, or throws,
 * such as an {@link HTTPError}.
 * @param {function({address: string}): (void|Promise<void>)} [options.onConnected] The page is connected, at first and after each
 * onDisconnected, by a connection without labels. Have the server label the connection at the address, such as by joining a room,
 * load what is new, and return the promise of it. If it fails, the page is disconnected, and the client connects again after a while.
 * If the connection drops meanwhile, onDisconnected runs, then this again for the next one, and how the first call ends does not matter.
 * @param {function(): void} [options.onDisconnected] The page has no connection, and gets no events until onConnected. The client goes
 * on trying to connect.
 * @param {function({status: number|undefined, message: string}): void} [options.onClosed] The client no longer tries. The
 * function at the URL refused it, with a status, or connArgs failed. Not called after close().
 * @returns {{key: string, address: string, close: function(): void}} The key that tells this page apart; the address of its
 * connection, which the client replaces from time to time, or "" if there is none; and a function to disconnect the page.
 */
export function connect(url, options = {}) {
	const client = new Client(url, options)
	return {
		key: client.key,
		get address() { return client.address },
		close: () => client.close(),
	}
}

// Client keeps a page connected, over one WebSocket at a time other than for a moment while one replaces another.
class Client {
	key = randomKey()
	#url
	#options
	#current = null // The connection of the page, or null
	#sockets = new Set() // The current one, the one that is opening, and those that were replaced, which stay open for their last replies
	#claimed = new Set() // The IDs of the last requests, which another connection may bring too
	#dialing = null // Tells the attempt that is under way from those that were abandoned, or null if there is none
	#isUp = null // What the page was last told, or null if nothing yet
	#isClosed = false
	#isAway = false // The page is in the back/forward cache
	#attempts = 0 // Since onConnected last completed
	#retry = null // The timer of the next attempt
	#listeners = {
		online: () => this.#retryNow(),
		visibilitychange: () => globalThis.document?.visibilityState === "visible" && this.#retryNow(),
		pagehide: () => this.#leave(),
		pageshow: () => this.#comeBack(),
	}

	constructor(url, options) {
		const parts = /^https?:\/\/([^/?#]+)(\/[^?#]*)?$/.exec(url)
		if (!parts) {
			throw new TypeError(`invalid URL '${url}', want https://hostname/path`)
		}
		this.#url = ingress + parts[1] + (parts[2] ?? "/")
		this.#options = options
		for (const [type, listener] of Object.entries(this.#listeners)) {
			globalThis.addEventListener?.(type, listener)
		}
		Promise.resolve().then(() => this.#dial()) // Once the page has the client
	}

	get address() {
		return this.#current?.address ?? ""
	}

	close() {
		if (this.#isClosed) {
			return
		}
		this.#isClosed = true
		for (const [type, listener] of Object.entries(this.#listeners)) {
			globalThis.removeEventListener?.(type, listener)
		}
		this.#hangUp()
	}

	// hangUp closes all connections, and abandons the attempt to make one.
	#hangUp() {
		clearTimeout(this.#retry)
		for (const socket of this.#sockets) {
			socket.close()
		}
		this.#sockets.clear()
		this.#current = null
		const abandoned = this.#dialing
		this.#dialing = null
		abandoned?.abort()
	}

	// dial opens a connection, in place of the current one if there is one, unless an attempt to is under way. It has the server allocate
	// one, and opens it. It is the current one from the moment that the server tells its address.
	async #dial() {
		if (this.#isClosed || this.#isAway || this.#dialing) {
			return
		}
		clearTimeout(this.#retry)
		const args = this.#args()
		if (this.#isClosed) {
			return // By the page, or since it failed to give its arguments
		}
		const attempt = new AbortController()
		this.#dialing = attempt
		let socket = null
		try {
			const allocation = await within(attempt, allocate(this.#url, this.#options.connHeaders, args, attempt.signal))
			if (this.#dialing !== attempt) {
				return
			}
			socket = new Socket(allocation, this, this.address)
			this.#sockets.add(socket)
			await within(attempt, new Promise((resolve, reject) => {
				socket.onConnected = resolve
				socket.onEnded = () => reject(new Error("the connection dropped"))
			}))
			socket.onEnded = () => this.#ended(socket)
		} catch (err) {
			if (this.#dialing === attempt) {
				this.#failed(socket, err)
			}
			return
		}
		if (this.#dialing === attempt) {
			this.#dialing = null
			await this.#use(socket)
		}
	}

	// use makes a connection the current one. If it has the labels of the one that it replaces, the page need not know. Otherwise the
	// page is connected anew, and has the connection labeled. If the page fails to, it is disconnected.
	async #use(socket) {
		const replaced = this.#current
		if (replaced && socket.hasTakenOver) {
			this.#current = socket
			socket.isReady = true
			this.#attempts = 0
			replaced.release()
			return
		}
		if (replaced) {
			this.#disconnect()
			await null // Until the page was told
			if (!this.#sockets.has(socket)) {
				return // It closed the client
			}
		}
		this.#current = socket
		this.#isUp = true
		const isDone = await this.#tell("onConnected", { address: socket.address }).then(() => true, () => false)
		if (this.#current !== socket) {
			return // It dropped meanwhile
		}
		if (!isDone) {
			this.#drop()
			return
		}
		socket.isReady = true
		this.#attempts = 0
		this.replace() // If it got go-away meanwhile
	}

	// replace dials if the current connection is to go away, once the page is done with onConnected for it. Those before it may still be
	// open for their last replies.
	replace() {
		if (this.#current?.isLeaving && this.#current.isReady) {
			this.#dial()
		}
	}

	// drop disconnects the page, and connects it again after a while.
	#drop() {
		this.#disconnect()
		if (!this.#dialing) {
			this.#retryLater()
		}
	}

	// disconnect closes the current connection, and tells the page. It leaves those that were replaced, over which the page may still
	// have to reply.
	#disconnect() {
		this.#current.close()
		this.#sockets.delete(this.#current)
		this.#current = null
		this.#down()
	}

	// failed gives up the attempt that is under way, and has another one follow, unless the server refused the page.
	#failed(socket, err) {
		if (err instanceof Refusal) {
			this.#end({ status: err.status, message: err.message })
			return
		}
		socket?.close()
		this.#sockets.delete(socket)
		const attempt = this.#dialing
		this.#dialing = null
		attempt.abort()
		if (!this.#current) {
			this.#down()
		}
		this.#retryLater()
	}

	// ended is called when a connection that had opened closes, other than by the client.
	#ended(socket) {
		if (this.#current === socket) {
			this.#drop()
		} else { // It was replaced, so how it closes does not matter
			this.#sockets.delete(socket)
			this.replace()
		}
	}

	// args returns the arguments that the page gives, in JSON. If it fails to, the client ends.
	#args() {
		try {
			const { connArgs } = this.#options
			return JSON.stringify({ ...(typeof connArgs === "function" ? connArgs() : connArgs), clientKey: this.key })
		} catch (err) {
			console.error(err)
			this.#end({ message: `connArgs failed: ${err?.message ?? err}` })
			return ""
		}
	}

	#down() {
		if (this.#isUp !== false) {
			this.#isUp = false
			this.#tell("onDisconnected").catch(() => {})
		}
	}

	#end(reason) {
		if (this.#isClosed) {
			return
		}
		this.close()
		this.#tell("onClosed", reason).catch(() => {})
	}

	// tell calls the page, unless the page closed the client, and returns the promise of it. It logs an error of the page.
	async #tell(event, ...args) {
		try {
			await null // Not within the code of the page that caused it
			if (!this.#isClosed || event === "onClosed") {
				await this.#options[event]?.(...args)
			}
		} catch (err) {
			console.error(err)
			throw err
		}
	}

	// retryLater dials after a random part of an interval that doubles, so that the clients of a replica that went away do
	// not all come back at once. A machine that is offline waits for the network instead.
	#retryLater() {
		clearTimeout(this.#retry)
		const interval = Math.min(retryMax, retryMin * 2 ** this.#attempts++)
		if (globalThis.navigator?.onLine === false) {
			return
		}
		this.#retry = setTimeout(() => this.#dial(), interval * Math.random())
	}

	// retryNow dials if the page has no connection, or is to replace it, rather than wait any longer.
	#retryNow() {
		if (this.#current) {
			this.replace()
		} else {
			this.#dial()
		}
	}

	#leave() {
		this.#isAway = true
		this.#hangUp()
	}

	#comeBack() {
		if (!this.#isAway) {
			return
		}
		this.#isAway = false
		this.#down() // The page missed what was sent meanwhile
		this.#dial()
	}

	// claim reports whether the page is to handle a request. It is not if it got the request on another connection already, or if it is
	// disconnected, when it gets no events.
	claim(id) {
		if (!this.#current || this.#claimed.has(id)) {
			return false
		}
		this.#claimed.add(id)
		if (this.#claimed.size > claimedMax) {
			const [oldest] = this.#claimed
			this.#claimed.delete(oldest)
		}
		return true
	}

	// serve calls the function of the page for a request, and returns its reply, with a body in JSON, or null if the caller no
	// longer waits.
	async serve({ path, hasQuery, body, deadline }, signal) {
		try {
			const serve = this.#options.functions?.[path]
			if (!serve) {
				throw new HTTPError(`the page serves nothing at ${path}`, 404)
			}
			if (hasQuery) {
				throw new HTTPError("a page takes its arguments in the body only: define the event with POST", 400)
			}
			const args = body.length > 0 ? JSON.parse(decoder.decode(body)) : {}
			if (performance.now() >= deadline) {
				return null
			}
			const results = (await serve(args, { signal })) ?? {}
			if (typeof results !== "object" || Array.isArray(results)) {
				throw new TypeError(`the function at ${path} must return an object of results`)
			}
			const { httpStatusCode: status = 200, ...out } = results
			if (!Number.isInteger(status) || status < 200 || status > 599) {
				throw new TypeError(`the function at ${path} returned an invalid httpStatusCode`)
			}
			const result = "httpResponseBody" in out ? out.httpResponseBody ?? null : out
			return { opCode: "Res", status, body: status === 204 || status === 304 ? "" : JSON.stringify(result) }
		} catch (err) {
			const isHTTPError = err instanceof HTTPError
			if (!isHTTPError) {
				console.error(err)
			}
			const status = isHTTPError && err.statusCode >= 400 && err.statusCode <= 599 ? Math.trunc(err.statusCode) : 500
			const properties = isHTTPError ? err.properties : {}
			const body = { err: { ...properties, error: String(err?.message ?? err), statusCode: status } }
			return { opCode: "Err", status, body: JSON.stringify(body) }
		}
	}
}

// Socket is one WebSocket, which carries requests of the ingress and the replies of the page, as HTTP/1.1 messages.
class Socket {
	address = null // Of the connection, once the ingress told it
	hasTakenOver = false // It opened with the labels of the connection that it replaces
	isReady = false // The page need not label it, or is done with onConnected
	onConnected = null
	onEnded = null
	#ws
	#client
	#partial = new Map() // Requests of which not all chunks arrived, by ID
	#goAwayID = null

	// The socket replaces the connection at an address, if any.
	constructor(allocation, client, replaced) {
		this.#client = client
		const query = `alloc=${allocation}` + (replaced && `&replaces=${replaced}`)
		this.#ws = new WebSocket(`${ingress.replace(/^http/, "ws")}sockets/connect?${query}`, protocol)
		this.#ws.binaryType = "arraybuffer"
		this.#ws.onmessage = (event) => {
			if (typeof event.data !== "string") {
				this.#receive(new Uint8Array(event.data)).catch((err) => console.error(err))
			}
		}
		this.#ws.onclose = () => {
			this.#forget()
			this.onEnded()
		}
	}

	// isLeaving tells whether the ingress asked to replace the connection.
	get isLeaving() {
		return this.#goAwayID !== null
	}

	// close closes the connection, of which the client hears no more.
	close() {
		this.#ws.onmessage = this.#ws.onclose = null
		this.#ws.close(1000)
		this.#forget()
	}

	// forget drops the requests of which not all chunks arrived.
	#forget() {
		for (const { timer } of this.#partial.values()) {
			clearTimeout(timer)
		}
		this.#partial.clear()
	}

	// release replies to go-away, by which the ingress knows that the client has another connection. It soon sends no new
	// requests on this one, and closes it once it has the replies to those before.
	release() {
		this.#send(this.#goAwayID, { opCode: "Res", status: 200, body: "" })
	}

	async #receive(bytes) {
		const request = this.#assemble(parseMessage(bytes))
		if (!request) {
			return
		}
		if (request.host.endsWith(":888")) {
			// The control requests of the ingress
			if (request.path === "/connected") {
				const { address, hasTakenOver } = JSON.parse(decoder.decode(request.body))
				this.address = address
				this.hasTakenOver = hasTakenOver
				this.onConnected()
			} else if (request.path === "/go-away") {
				this.#goAwayID = request.id
				this.#client.replace()
			}
			return
		}
		if (!this.#client.claim(request.id)) {
			this.#send(request.id, { opCode: "Nop", status: 200, body: "" })
			return
		}
		const budget = startBudget(request.deadline - performance.now())
		const reply = await this.#client.serve(request, budget.signal)
		budget.stop()
		if (reply && performance.now() < request.deadline) { // The signal does not fire while a function holds up the page
			this.#send(request.id, reply)
		}
	}

	// assemble joins the chunks of a request, and returns it once it has them all.
	#assemble(message) {
		const now = performance.now()
		if (message.count === 1) {
			return { ...message, deadline: now + message.budget }
		}
		let partial = this.#partial.get(message.id)
		if (!partial) {
			const { id, budget } = message
			const timer = setTimeout(() => this.#partial.delete(id), budget) // The ingress gave up on it
			partial = { ...message, deadline: now + budget, chunks: [], missing: message.count, timer }
			this.#partial.set(id, partial)
		}
		partial.chunks[message.index - 1] = message.body
		partial.missing--
		if (partial.missing > 0) {
			return null
		}
		clearTimeout(partial.timer)
		this.#partial.delete(message.id)
		return { ...partial, body: join(partial.chunks) }
	}

	#send(id, { opCode, status, body }) {
		if (this.#ws.readyState !== 1) { // Open
			return
		}
		const bytes = encoder.encode(body)
		const count = Math.max(1, Math.ceil(bytes.length / chunkBytes))
		for (let index = 1; index <= count; index++) {
			const head = [
				`HTTP/1.1 ${status} ${opCode === "Err" ? "Error" : "OK"}`,
				`Microbus-Op-Code: ${opCode}`,
				`Microbus-Msg-Id: ${id}`,
				"Content-Type: application/json",
			]
			if (count > 1) {
				head.push(`Microbus-Fragment: ${index}/${count}`)
			}
			const chunk = bytes.subarray((index - 1) * chunkBytes, index * chunkBytes)
			this.#ws.send(join([encoder.encode(head.join("\r\n") + "\r\n\r\n"), chunk]))
		}
	}
}

// parseMessage reads an HTTP/1.1 request, of which this may be one chunk.
function parseMessage(bytes) {
	let end = 0
	while (end < bytes.length && !(bytes[end] === 13 && bytes[end + 1] === 10 && bytes[end + 2] === 13 && bytes[end + 3] === 10)) {
		end++
	}
	const [start, ...lines] = decoder.decode(bytes.subarray(0, end)).split("\r\n")
	const headers = {}
	for (const line of lines) {
		const colon = line.indexOf(":")
		headers[line.slice(0, colon).toLowerCase()] = line.slice(colon + 1).trim()
	}
	const [index, count] = (headers["microbus-fragment"] ?? "1/1").split("/").map(Number)
	const [path, query] = start.split(" ")[1].split("?")
	return {
		path,
		hasQuery: Boolean(query),
		host: headers.host ?? "",
		id: headers["microbus-msg-id"],
		budget: Number(headers["microbus-time-budget"]),
		body: bytes.subarray(end + 4),
		index,
		count,
	}
}

function join(parts) {
	const joined = new Uint8Array(parts.reduce((length, part) => length + part.length, 0))
	let offset = 0
	for (const part of parts) {
		joined.set(part, offset)
		offset += part.length
	}
	return joined
}

// startBudget returns a signal that fires after a number of milliseconds, unless it is stopped.
function startBudget(ms) {
	const controller = new AbortController()
	const timer = setTimeout(() => controller.abort(), Math.min(ms, 2 ** 31 - 1))
	return {
		signal: controller.signal,
		stop: () => clearTimeout(timer),
	}
}

// Refusal is why the server does not accept the page, with the status of its answer, if it has one.
class Refusal extends Error {
	constructor(message, status) {
		super(message)
		this.status = status
	}
}

// within awaits a step of an attempt to connect, which fails when its time is up, or when the attempt is given up.
async function within(attempt, step) {
	let fail
	const failure = new Promise((_, reject) => { fail = reject })
	const giveUp = () => fail(new Error("given up"))
	const timer = setTimeout(() => fail(new Error("timeout")), dialTimeout)
	attempt.signal.addEventListener("abort", giveUp)
	try {
		return await Promise.race([step, failure])
	} finally {
		clearTimeout(timer)
		attempt.signal.removeEventListener("abort", giveUp)
	}
}

// allocate has the function at the URL accept the page, and returns the allocation that it gets. It throws a Refusal
// if there is no point in trying again.
async function allocate(url, connHeaders, args, signal) {
	const headers = typeof connHeaders === "function" ? await connHeaders() : connHeaders
	const res = await fetch(url, {
		method: "POST",
		headers: { ...headers, "Content-Type": "application/json" },
		body: args,
		credentials: "include",
		redirect: "manual",
		signal,
	})
	if (res.type === "opaqueredirect") { // Such as to a page to sign in, with a status of 0
		throw new Refusal("the server redirected")
	}
	const body = await res.json().catch(() => null)
	if (res.ok && body) {
		if (typeof body.allocation === "string" && /^[\w-]+$/.test(body.allocation)) {
			return body.allocation
		}
		throw new Refusal(`no allocation from ${url}`)
	}
	const message = body?.err?.error ?? res.statusText
	if (res.status === 404) { // The microservice may be down for a moment, or the URL is wrong
		console.warn(`nothing at ${url}, trying again`)
	} else if (res.status >= 400 && res.status < 500 && res.status !== 408 && res.status !== 429) {
		throw new Refusal(message, res.status)
	}
	throw new Error(message)
}

// randomKey returns a key that no one can guess, so that another page cannot take itself for this one.
function randomKey() {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	return Array.from(crypto.getRandomValues(new Uint8Array(24)), (b) => alphabet[b % alphabet.length]).join("")
}
