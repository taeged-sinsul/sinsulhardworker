export function fakeHTTP() {
    const calls = []
    const queue = []
    return {
        calls,
        reply(body, statusCode = 200, headers = {}) {
            const json = typeof body !== "string"
            queue.push({
                statusCode,
                headers: { "Content-Type": [json ? "application/json" : "text/html"], ...headers },
                body: Buffer.from(json ? JSON.stringify(body) : body),
            })
        },
        send(request) {
            calls.push(structuredClone(request))
            if (!queue.length) throw Error("Unexpected HTTP request " + request.url)
            return queue.shift()
        },
    }
}
