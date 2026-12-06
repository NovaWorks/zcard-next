var routes = { hello: function (req) { return { body: { hello: req.body && req.body.order, kind: req.caller.kind } }; } };
