describe("koda custom service smoke plugin", function()
  it("loads the smoke plugin handler inside the test container", function()
    local handler = require "kong.plugins.koda-smoke.handler"
    assert.equal("0.1.0", handler.VERSION)
  end)
end)