-- Integration spec for the go-hello Go plugin.
--
-- Koda builds main.go into a binary and configures Kong's embedded plugin
-- server (KONG_PLUGINSERVER_*) so the test Kong started by spec.helpers loads
-- it. External (Go) plugin schemas can only be resolved by a *running* Kong
-- (which spawns the plugin server), not by the bare busted Lua process — so we
-- pass the plugin-server config to start_kong and configure the
-- service/route/plugin through the Admin API rather than via blueprints.
--
-- The plugin terminates the request itself (kong.response.exit) so the test is
-- deterministic and needs no live upstream.
local helpers = require "spec.helpers"

local PLUGIN_NAME = "go-hello"

describe(PLUGIN_NAME .. " (access)", function()
  local proxy_client
  local admin_client

  lazy_setup(function()
    -- Reset the database; do NOT ask get_db_utils to load the external plugin
    -- schema (the test process cannot spawn the plugin server to query it).
    helpers.get_db_utils("postgres", { "routes", "services", "plugins" })

    -- Koda injects the plugin-server settings for declared Go plugins into the
    -- temporary kong_tests.conf used by spec.helpers.start_kong. The test only
    -- needs to enable the plugin by name here.
    assert(helpers.start_kong({
      database = "postgres",
      plugins = "bundled," .. PLUGIN_NAME,
    }))

    admin_client = helpers.admin_client()

    local res = assert(admin_client:send({
      method = "POST",
      path = "/services",
      headers = { ["Content-Type"] = "application/json" },
      body = { name = "go-svc", url = "http://127.0.0.1:15555" },
    }))
    assert.res_status(201, res)

    res = assert(admin_client:send({
      method = "POST",
      path = "/services/go-svc/routes",
      headers = { ["Content-Type"] = "application/json" },
      body = { name = "go-route", hosts = { "test.example.com" } },
    }))
    assert.res_status(201, res)

    res = assert(admin_client:send({
      method = "POST",
      path = "/services/go-svc/plugins",
      headers = { ["Content-Type"] = "application/json" },
      body = { name = PLUGIN_NAME, config = { message = "hi-from-go" } },
    }))
    assert.res_status(201, res)
  end)

  lazy_teardown(function()
    if admin_client then
      admin_client:close()
    end
    helpers.stop_kong()
  end)

  before_each(function()
    proxy_client = helpers.proxy_client()
  end)

  after_each(function()
    if proxy_client then
      proxy_client:close()
    end
  end)

  it("runs the Go plugin and returns its header", function()
    -- Retry briefly: route/plugin config propagates asynchronously after the
    -- Admin API writes.
    helpers.wait_until(function()
      local res = proxy_client:get("/", {
        headers = { host = "test.example.com" },
      })
      res:read_body()
      return res.status == 200 and res.headers["x-koda-go"] == "hi-from-go"
    end, 15)
  end)
end)
