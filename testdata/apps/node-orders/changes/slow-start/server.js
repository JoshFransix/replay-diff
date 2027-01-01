const http = require('node:http')
const { randomUUID } = require('node:crypto')

const sessions = new Map()
const orders = new Map()

function present(order) {
  return { id: order.id, quantity: order.quantity, customer: { name: order.customer } }
}

async function readJson(req) {
  let text = ''
  for await (const chunk of req) text += chunk
  return JSON.parse(text)
}

async function handle(req) {
  const route = `${req.method} ${req.url}`
  if (route === 'GET /health') return [200, { status: 'ok' }]
  if (route === 'POST /api/login') {
    const { email } = await readJson(req)
    const token = randomUUID()
    sessions.set(token, email.split('@')[0])
    return [200, { token }]
  }

  const customer = sessions.get((req.headers.authorization ?? '').replace('Bearer ', ''))
  if (!customer) return [401, { error: 'sign in first' }]
  if (route === 'POST /api/orders') {
    const { quantity } = await readJson(req)
    const order = { id: orders.size + 1, quantity, customer }
    orders.set(String(order.id), order)
    return [201, { data: present(order) }]
  }
  const order = orders.get(req.url.replace('/api/orders/', ''))
  return order ? [200, { data: present(order) }] : [404, { error: 'not found' }]
}

const server = http.createServer(async (req, res) => {
  const [status, body] = await handle(req)
  res.writeHead(status, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(body))
})

setTimeout(() => server.listen(8080), 120_000)
