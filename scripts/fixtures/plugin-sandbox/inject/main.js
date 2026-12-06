var routes = { hello: function (req) { return { body: { hello: req.body && req.body.name, kind: req.caller.kind } }; } };
