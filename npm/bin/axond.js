#!/usr/bin/env node
"use strict";

const { runMain } = require("./cli");

if (require.main === module) {
  runMain(process.argv.slice(2), { binName: "axond" });
}
