// Checks every body the Go tests record under aguistore/testdata/agui/directory
// and aguiadk/testdata/agui/mentions against the web component's server contract: the JSON Schemas that
// @artooi/agents-web-components ships under docs/contract/, at the version
// package.json pins. go-services conforms to that contract; it does not define it.
//
// Every schema is read from the installed package and added to one Ajv (draft
// 2020-12) under its own $id, a raw-GitHub URL, so a cross-file reference such as
// agents.schema.json's `threads.schema.json#/$defs/row` resolves offline. Nothing
// is fetched.
//
// Each file in either directory must be mapped to the schema pointer its route
// answers with, or named as exempt with the reason; a new golden that is neither
// fails, so it cannot slip past the contract unchecked.
//
// Run it with `npm ci --ignore-scripts && node verify-contract.mjs` in this
// directory. It exits non-zero when any body fails, naming the file and each
// error.

import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { Ajv2020 } from "ajv/dist/2020.js";

const here = dirname(fileURLToPath(import.meta.url));
const pinned = JSON.parse(readFileSync(join(here, "package.json"), "utf8")).dependencies[
  "@artooi/agents-web-components"
];
const pkg = join(here, "node_modules", "@artooi", "agents-web-components");
const installed = JSON.parse(readFileSync(join(pkg, "package.json"), "utf8")).version;
if (installed !== pinned) {
  console.error(`FAIL the installed web component is ${installed}, package.json pins ${pinned}`);
  process.exit(1);
}

const contract = join(pkg, "docs", "contract");
const ajv = new Ajv2020({ allErrors: true, strict: false });
const ids = {};
for (const name of readdirSync(contract).filter((n) => n.endsWith(".schema.json"))) {
  const schema = JSON.parse(readFileSync(join(contract, name), "utf8"));
  ajv.addSchema(schema);
  ids[name] = schema.$id;
}

function validator(file, pointer) {
  if (!(file in ids)) {
    throw new Error(`the web component ${installed} ships no ${file}`);
  }
  return ajv.compile({ $ref: `${ids[file]}#${pointer}` });
}

// The directory's routes: GET agents/ answers the directory, GET inbox/ the
// inbox. A Runs handler's: GET runs/ answers the index, and resume/ and fork/ of
// a run with nothing to continue the refusal. capabilities.json is one agent's
// AgentCapabilities as the directory entry carries it, so it is checked as that
// entry's `capabilities` member. That pointer only asks for an object:
// verify-transcripts.mjs checks its keys against @ag-ui/core's
// AgentCapabilitiesSchema. capabilities-document.json is the capabilities
// document, which names every surface the package knows, checked below against
// the contract's own list. The mentions bodies are aguiadk.MentionCatalog's.
const surfaces = {
  "agents.json": ["agents.schema.json", "/$defs/directory"],
  "agents-mentions.json": ["agents.schema.json", "/$defs/directory"],
  "capabilities-document.json": ["capabilities.schema.json", ""],
  "mentions-triggers.json": ["mentions.schema.json", "/$defs/triggers"],
  "mentions-matches.json": ["mentions.schema.json", "/$defs/matches"],
  "inbox.json": ["agents.schema.json", "/$defs/inbox"],
  "capabilities.json": ["agents.schema.json", "/$defs/entry/properties/capabilities"],
  "runs.json": ["runs.schema.json", "/$defs/index"],
  "runs-missing.json": ["runs.schema.json", "/$defs/error"],
};
const exempt = {};

const files = [];
const paths = {};
for (const [module, folder] of [["aguistore", "directory"], ["aguiadk", "mentions"]]) {
  const directory = join(here, "..", "..", module, "testdata", "agui", folder);
  const found = readdirSync(directory).filter((name) => name.endsWith(".json")).sort();
  if (found.length === 0) {
    console.error(`no bodies in ${directory}`);
    process.exit(1);
  }
  for (const name of found) {
    if (name in paths) {
      console.error(`FAIL ${name} is recorded by two modules`);
      process.exit(1);
    }
    files.push(name);
    paths[name] = join(directory, name);
  }
}

let failed = 0;
for (const name of files) {
  try {
    if (name in exempt) {
      console.log(`skip ${name}: ${exempt[name]}`);
      continue;
    }
    if (!(name in surfaces)) {
      throw new Error("no surface schema is mapped to it in verify-contract.mjs");
    }
    const [file, pointer] = surfaces[name];
    const validate = validator(file, pointer);
    if (!validate(JSON.parse(readFileSync(paths[name], "utf8")))) {
      const errors = validate.errors.map((e) => `${e.instancePath || "/"} ${e.message}`);
      throw new Error(`fails ${file}#${pointer}: ${errors.join("; ")}`);
    }
    console.log(`ok   ${name} (${file}#${pointer})`);
  } catch (err) {
    failed++;
    console.error(`FAIL ${name}: ${err.message}`);
  }
}
for (const name of Object.keys(surfaces)) {
  if (!files.includes(name)) {
    failed++;
    console.error(`FAIL ${name}: mapped to a surface but not recorded`);
  }
}

// The document names every Surface constant, and the contract's list is the
// truth for them. The five it leaves out are not the document's to name: itself,
// the run, and the directory's own routes.
const unnamed = ["capabilities", "run", "agents", "inbox", "answers"];
const listed = JSON.parse(readFileSync(join(contract, "surfaces.json"), "utf8")).surfaces;
const expected = Object.keys(listed).filter((name) => !unnamed.includes(name)).sort();
const named = JSON.parse(readFileSync(paths["capabilities-document.json"], "utf8")).surfaces.sort();
if (JSON.stringify(named) !== JSON.stringify(expected)) {
  failed++;
  console.error(`FAIL aguistore's surfaces are ${named}; the contract's are ${expected}`);
} else {
  console.log(`ok   ${named.length} surface names (surfaces.json)`);
}
process.exit(failed === 0 ? 0 : 1);
