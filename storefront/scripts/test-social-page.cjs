const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const ts = require("typescript");

(async () => {
  const source = fs.readFileSync(
    path.join(__dirname, "../src/social-page/model.ts"),
    "utf8",
  );
  const code = ts.transpileModule(source, {
    compilerOptions: {
      target: ts.ScriptTarget.ES2022,
      module: ts.ModuleKind.ES2022,
    },
  }).outputText;
  const {
    parseBatch,
    supportsProductBatch,
    randomQuantity,
    importProductLinks,
    batchParameters,
    validateParameters,
    quoteTotal,
    walletQuoteMatches,
  } = await import(
    "data:text/javascript;base64," + Buffer.from(code).toString("base64")
  );
  assert.equal(
    walletQuoteMatches({ base_cents: 392, total_cents: 392 }, 392),
    true,
  );
  assert.equal(
    walletQuoteMatches(
      { base_cents: 392, total_cents: 392, fee_cents: 0 },
      392,
    ),
    true,
  );
  assert.equal(
    walletQuoteMatches(
      { base_cents: 392, total_cents: 393, fee_cents: 1 },
      392,
    ),
    false,
  );
  assert.equal(
    walletQuoteMatches({ base_cents: 392, total_cents: 392 }, 391),
    false,
  );
  const schema = {
    version: 1,
    revision: "fixture",
    purchasable: true,
    quantity: {
      mode: "explicit",
      field: "quantity",
      min: 100,
      max: 1000,
      step: 100,
    },
    fields: [
      { key: "link", type: "url", required: true },
      { key: "quantity", type: "integer", required: true },
    ],
  };
  assert.equal(supportsProductBatch(schema), true);
  assert.equal(randomQuantity(schema, '100', '300', () => 0), '100');
  assert.equal(randomQuantity(schema, '100', '300', () => 0.999999), '300');
  assert.equal(randomQuantity({...schema, quantity:{...schema.quantity, step_base:25}}, '125', '325', () => 0.5), '225');
  for(const bounds of [['50','100'],['300','100'],['100','1100'],['120','150'],['1.5','300'],['NaN','300']]) assert.throws(() => randomQuantity(schema,...bounds));
  assert.equal(supportsProductBatch({...schema, fields:[...schema.fields,{key:'comments',type:'lines',required:true}]}),false);
  assert.deepEqual(importProductLinks('https://example.test/a | 100\nhttps://example.test/b\t200'),[{link:'https://example.test/a',quantity:'100'},{link:'https://example.test/b',quantity:'200'}]);
  for(const text of ['', 'javascript:alert(1)', Array(21).fill('https://example.test').join('\n')]) assert.throws(()=>importProductLinks(text));
  const input = "S12 | https://example.com/a | 100";
  assert.deepEqual(parseBatch(input), [
    { line: 1, productId: 12, link: "https://example.com/a", quantity: "100" },
  ]);
  assert.equal(parseBatch("\n" + input + "\n\n" + input)[1].line, 4);
  assert.equal(
    parseBatch([input, input].join("\n")).length,
    2,
    "explicit duplicate rows remain separate intended orders",
  );
  for (const value of [
    "",
    "12 | https://example.com | 100",
    "S1 | javascript:alert(1) | 100",
    "S1 | https://example.com | -1",
    "S1 | https://example.com | 0",
    "S1 | https://example.com | 1.5",
    "S9007199254740992 | https://example.com | 100",
    Array(21).fill(input).join("\n"),
  ])
    assert.throws(() => parseBatch(value));
  assert.equal(parseBatch(Array(20).fill(input).join("\n")).length, 20);
  assert.deepEqual(batchParameters(schema, parseBatch(input)[0]), {
    link: "https://example.com/a",
    quantity: "100",
  });
  assert.throws(() =>
    batchParameters(schema, { link: "https://example.com", quantity: "50" }),
  );
  assert.throws(() =>
    batchParameters(schema, { link: "https://example.com", quantity: "150" }),
  );
  assert.throws(() =>
    batchParameters(
      {
        ...schema,
        fields: [
          ...schema.fields,
          { key: "comments", type: "lines", required: true },
        ],
      },
      parseBatch(input)[0],
    ),
  );
  assert.throws(() =>
    batchParameters(
      { ...schema, quantity: { mode: "derived_lines" } },
      parseBatch(input)[0],
    ),
  );
  assert.throws(() =>
    batchParameters({ ...schema, purchasable: false }, parseBatch(input)[0]),
  );
  assert.deepEqual(
    validateParameters(schema, {
      link: "https://example.com",
      quantity: "1000",
    }),
    {},
  );
  assert.ok(
    validateParameters(schema, { link: "file:///etc/passwd", quantity: "1100" })
      .link,
  );
  assert.ok(
    validateParameters(schema, {
      link: "https://example.com",
      quantity: "1100",
    }).quantity,
  );
  const lines = {
    ...schema,
    quantity: {
      mode: "derived_lines",
      lines_field: "comments",
      line_policy: "nonempty",
    },
    fields: [
      {
        key: "comments",
        type: "lines",
        required: true,
        min_items: 2,
        disallow_blank_lines: true,
      },
    ],
  };
  assert.ok(validateParameters(lines, { comments: "a\n\nb" }).comments);
  assert.deepEqual(validateParameters(lines, { comments: "a\nb" }), {});
  assert.equal(quoteTotal([{ amount: 41 }, { amount: 82 }]), 123);
  assert.throws(() => quoteTotal([{ amount: 0 }]));
  assert.throws(() =>
    quoteTotal([{ amount: Number.MAX_SAFE_INTEGER }, { amount: 1 }]),
  );
  console.log(
    "PASS service-page batch parsing, limits, required fields, quantities, URL rules and integer totals",
  );
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
