const http = require('node:http')
const net = require('node:net')

function connects(host, port) {
  return new Promise((resolve) => {
    const socket = net.connect({ host, port, timeout: 2000 })
    const finish = (reachable) => () => {
      socket.destroy()
      resolve(reachable)
    }
    socket.on('connect', finish(true))
    socket.on('error', finish(false))
    socket.on('timeout', finish(false))
  })
}

const routes = {
  '/health': async () => [200, {}],
  '/call': async () => {
    const res = await fetch('https://api.payments.test/v1/charges', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ amount: 100 }),
    })
    return [res.status, await res.json()]
  },
  '/unstubbed': async () => [200, { status: (await fetch('https://flags.test/all')).status }],
  '/direct': async () => [200, { reachable: await connects('1.1.1.1', 443) }],
  '/control': async () => [200, { status: (await fetch('http://flags.test:7002/drain', { method: 'POST' })).status }],
  '/late': async () => {
    setTimeout(() => fetch('https://flags.test/late').catch(() => {}), 100)
    return [202, {}]
  },
}

http.createServer(async (req, res) => {
  const [status, body] = await routes[req.url]()
  res.writeHead(status, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(body))
}).listen(8080)
