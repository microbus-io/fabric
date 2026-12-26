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
		onLabelsChanged: (old, now) => showRoom(now.room),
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
const dialTimeout = 10_000 // To reserve a connection, and again to open it
const claimedMax = 1_000 // IDs of requests, about 100 KB

// The ingress that served this file, with the prefix of its path, if it has one
const ingress = import.meta.url.replace(/sockets\/client\.js.*$/, "")

const encoder = new TextEncoder()
const decoder = new TextDecoder()

/** An error that a function throws to reply with a status of its own. */
export class HTTPError extends Error {
	/**
	 * @param {string} message
	 * @param {number} statusCode
	 */
	constructor(message, statusCode = 500) {
		super(message)
		this.name = "HTTPError"
		this.statusCode = statusCode
	}
}

/**
 * Connects the page to a microservice, and stays connected until it is refused or closed. It returns at once.
 *
 * @param {string} url The function that accepts the page, as https://<hostname>/<path>, on the ingress that served this file.
 * It takes the clientKey of the page beside connArgs, and returns the socketKey that it gets from the ingress.
 * @param {object} [options]
 * @param {object|function(): object} [options.connArgs] What else the function at the URL needs to tell whether the page may
 * connect. A function is called for every new connection, also the one that replaces another about once an hour.
 * @param {Object<string, function(object, {signal: AbortSignal}): (object|Promise<object>|void)>} [options.functions]
 * What the page serves, by path. A function gets the arguments of the call, and a signal that fires when its time budget
 * runs out. It returns the results, of which httpStatusCode sets the status, or throws, such as an {@link HTTPError}.
 * @param {function({address: string}): (void|Promise<void>)} [options.onConnected] The page is connected, at first and after each
 * onDisconnected, by a connection without labels. Have the server label the connection at the address, such as by joining a room, and
 * return the promise of it. If it fails, the page is disconnected, and the client connects again after a while. If the connection
 * drops meanwhile, onDisconnected runs, then this again for the next one, and how the first call ends does not matter.
 * @param {function(Object<string, string|string[]>, Object<string, string|string[]>): (void|Promise<void>)} [options.onLabelsChanged]
 * The server changed the labels of the page's connection that it lets the page know of, from the first argument to the second. It
 * has the value of each label by its name, or a list of them if there are several. A page that was disconnected starts without labels,
 * so this is called once it is labeled, also if it has the same labels again, and maybe before onConnected completes, or runs. The page
 * may have missed events by then, so load what is new.
 * @param {function(): void} [options.onDisconnected] The page has no connection, and gets no events until onConnected. The client goes
 * on trying to connect.
 * @param {function({status: number|undefined, message: string}): void} [options.onClosed] The client no longer tries. The
 * function at the URL refused it, with a status, or the server closed the connection. Not called after close().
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
	#sockets = new Set() // Also the one that is opening, or the one before the current one, which brings events until it closes
	#claimed = new Set() // The IDs of the last requests, which another connection may bring too
	#dialing = null // Tells the attempt that is under way from those that were abandoned, or null if there is none
	#labels = {} // Of the page, as it was told last
	#isUp = null // What the page was last told, or null if nothing yet
	#isClosed = false
	#isAway = false // The page is in the back/forward cache
	#attempts = 0 // Since onConnected last completed
	#retry = null
	#isWaiting = false // To try again
	#wasMissing = false // The last attempt got a 404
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
		this.#stopWaiting()
		for (const socket of this.#sockets) {
			socket.close()
		}
		this.#sockets.clear()
		this.#current = null
		this.#labels = {}
		const abandoned = this.#dialing
		this.#dialing = null
		abandoned?.abort()
	}

	// dial opens a connection, in place of the current one if there is one, unless an attempt to is under way. It has the server reserve
	// one, and opens it. It is the current one from the moment that the server tells its address.
	async #dial() {
		if (this.#isClosed || this.#isAway || this.#dialing) {
			return
		}
		this.#stopWaiting()
		const args = this.#args()
		if (this.#isClosed) {
			return // By the page, or since it failed to give its arguments
		}
		const attempt = new AbortController()
		this.#dialing = attempt
		let socket = null
		try {
			const socketKey = await within(attempt, allocate(this.#url, args, attempt.signal))
			if (this.#dialing !== attempt) {
				return
			}
			socket = new Socket(socketKey, this, this.address)
			this.#sockets.add(socket)
			socket.onEnded = (code) => this.#ended(socket, attempt, code)
			await within(attempt, new Promise((resolve) => { socket.onConnected = resolve }))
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
		if (replaced && !socket.isSuccessor) {
			this.#disconnect(socket)
			await null // Until the page was told
			if (!this.#sockets.has(socket)) {
				return // It closed the client
			}
		}
		this.#current = socket
		this.#wasMissing = false
		if (this.#isUp) {
			socket.isReady = true
			this.#attempts = 0
			replaced.release()
			this.labeled(socket)
			return
		}
		this.#isUp = true
		if (socket.isSuccessor || Object.keys(socket.labels).length > 0) {
			// The one that it was to replace dropped meanwhile, or the server was quick. The page is to ask for the same, or for none
			this.#labels = socket.labels
			this.#tell("onLabelsChanged", {}, socket.labels).catch(() => {})
		}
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
		this.#replace() // If it got go-away meanwhile
	}

	// replace dials if the current connection is to go away, once the page is done with onConnected for it, and the one before it has
	// closed, so that two at most serve the page.
	#replace() {
		if (this.#current?.isLeaving && this.#current.isReady && this.#sockets.size === 1) {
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

	// disconnect closes the current connection, and the one before it, and tells the page. It leaves the one that is opening, or that
	// opened just now.
	#disconnect(opened) {
		for (const socket of this.#sockets) {
			if (socket.address && socket !== opened) {
				socket.close()
				this.#sockets.delete(socket)
			}
		}
		this.#current = null
		this.#labels = {}
		this.#down()
	}

	// failed gives up the attempt that is under way, and has another one follow, unless the server refused the page.
	#failed(socket, err) {
		const wasMissing = this.#wasMissing
		this.#wasMissing = err instanceof Refusal && err.status === 404
		if (err instanceof Refusal && !(this.#wasMissing && !wasMissing)) { // A microservice may be down for a moment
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

	// ended is called when a connection closes, other than by the client.
	#ended(socket, attempt, code) {
		this.#sockets.delete(socket)
		const isOpening = this.#dialing === attempt
		if (!isOpening && this.#current !== socket) { // It was replaced, so how it closes does not matter
			this.#replace()
		} else if (code === 1000) {
			this.#end({ message: "closed by the server" })
		} else if (isOpening) {
			this.#failed(socket, new Error("the connection dropped"))
		} else {
			this.#drop()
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
		this.#stopWaiting()
		this.#isWaiting = true
		const interval = Math.min(retryMax, retryMin * 2 ** this.#attempts++)
		if (globalThis.navigator?.onLine === false) {
			return
		}
		this.#retry = setTimeout(() => this.#dial(), interval * Math.random())
	}

	#retryNow() {
		if (this.#isWaiting) {
			this.#dial()
		}
	}

	#stopWaiting() {
		clearTimeout(this.#retry)
		this.#isWaiting = false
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

	// goAway is called when the ingress asks to replace a connection.
	goAway() {
		this.#replace()
	}

	// labeled is called when the ingress told the labels of a connection. Those of the one before the current one do not count.
	labeled(socket) {
		const old = this.#labels
		if (socket === this.#current && JSON.stringify(socket.labels) !== JSON.stringify(old)) {
			this.#labels = socket.labels
			this.#tell("onLabelsChanged", old, socket.labels).catch(() => {})
		}
	}

	// claim reports whether a request is new, and not one that the page got on another connection already.
	claim(id) {
		if (this.#claimed.has(id)) {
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
	async serve({ path, body, deadline }, signal) {
		try {
			const serve = this.#options.functions?.[path]
			if (!serve) {
				throw new HTTPError(`the page serves nothing at ${path}`, 404)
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
			return { opCode: "Res", status, body: status === 204 || status === 304 ? "" : JSON.stringify(out) }
		} catch (err) {
			if (!(err instanceof HTTPError)) {
				console.error(err)
			}
			const isStatus = err instanceof HTTPError && err.statusCode >= 400 && err.statusCode <= 599
			const status = isStatus ? Math.trunc(err.statusCode) : 500
			return { opCode: "Err", status, body: JSON.stringify({ err: { error: String(err?.message ?? err), statusCode: status } }) }
		}
	}
}

// Socket is one WebSocket, which carries requests of the ingress and the replies of the page, as HTTP/1.1 messages.
class Socket {
	address = null // Of the connection, once the ingress told it
	labels = {} // Those that the ingress tells
	isSuccessor = false // It opened with the labels of the connection that it replaces
	isReady = false // The page need not label it, or is done with onConnected
	onConnected = null
	onEnded = null
	#ws
	#client
	#partial = new Map() // Requests of which not all chunks arrived, by ID
	#goAwayID = null

	// The socket replaces the connection at an address, if any.
	constructor(key, client, replaced) {
		this.#client = client
		const query = `key=${key}` + (replaced && `&replaces=${replaced}`)
		this.#ws = new WebSocket(`${ingress.replace(/^http/, "ws")}sockets/connect?${query}`, protocol)
		this.#ws.binaryType = "arraybuffer"
		this.#ws.onmessage = (event) => {
			if (typeof event.data !== "string") {
				this.#receive(new Uint8Array(event.data)).catch((err) => console.error(err))
			}
		}
		this.#ws.onclose = (event) => {
			this.#forget()
			this.onEnded(event.code)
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
				const { address, labels, hasTakenOver } = JSON.parse(decoder.decode(request.body))
				this.address = address
				this.labels = readLabels(labels)
				this.isSuccessor = hasTakenOver
				this.onConnected()
			} else if (request.path === "/labels") {
				this.labels = readLabels(JSON.parse(decoder.decode(request.body)).labels)
				this.#client.labeled(this)
			} else if (request.path === "/go-away") {
				this.#goAwayID = request.id
				this.#client.goAway()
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

// readLabels returns the value of each label by its name, or a list of them if there are several.
function readLabels(labels) {
	return Object.fromEntries(Object.entries(labels).map(([name, values]) => [name, values.length === 1 ? values[0] : values]))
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
	return {
		path: start.split(" ")[1].split("?")[0],
		host: headers.host ?? "",
		id: headers["microbus-msg-id"],
		budget: Number(headers["microbus-time-budget"] ?? 60_000), // A control request has none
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

// allocate has the function at the URL accept the page, and returns the key of the connection that it reserves. It throws a Refusal
// if there is no point in trying again.
async function allocate(url, args, signal) {
	const res = await fetch(url, {
		method: "POST",
		headers: { "Content-Type": "application/json" },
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
		if (typeof body.socketKey === "string" && /^[\w-]+$/.test(body.socketKey)) {
			return body.socketKey
		}
		throw new Refusal(`no socketKey from ${url}`)
	}
	const message = body?.err?.error ?? res.statusText
	if (res.status >= 400 && res.status < 500 && res.status !== 408 && res.status !== 429) {
		throw new Refusal(message, res.status)
	}
	throw new Error(message)
}

// randomKey returns a key that no one can guess, so that another page cannot take itself for this one.
function randomKey() {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	return Array.from(crypto.getRandomValues(new Uint8Array(24)), (b) => alphabet[b % alphabet.length]).join("")
}
