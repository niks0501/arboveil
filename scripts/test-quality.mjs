const testRunnerNames = new Set(['test', 'it', 'describe', 'suite', 'before', 'after', 'beforeEach', 'afterEach']);
const focusMethods = new Set(['only', 'skip', 'todo']);
const assertEqMethods = new Set(['equal', 'strictEqual', 'deepEqual', 'deepStrictEqual']);

function fail(path, text, offset, message) {
  const line = text.slice(0, offset).split(/\r\n|[\n\r\u2028\u2029]/).length;
  throw new Error(`${path}:${line}: ${message}`);
}

function memberName(node) {
  if (!node) return null;
  if (node.type === 'MemberExpression') {
    if (!node.computed && node.property?.type === 'Identifier') return node.property.name;
    if (node.computed && node.property?.type === 'Literal' && typeof node.property.value === 'string') {
      return node.property.value;
    }
  }
  return null;
}

function collectPatternNames(pattern, out) {
  if (!pattern) return;
  switch (pattern.type) {
    case 'Identifier':
      out.add(pattern.name);
      break;
    case 'AssignmentPattern':
      collectPatternNames(pattern.left, out);
      break;
    case 'RestElement':
      collectPatternNames(pattern.argument, out);
      break;
    case 'ArrayPattern':
      for (const el of pattern.elements ?? []) collectPatternNames(el, out);
      break;
    case 'ObjectPattern':
      for (const prop of pattern.properties ?? []) {
        collectPatternNames(prop.type === 'RestElement' ? prop.argument : prop.value, out);
      }
      break;
  }
}

function isPrimitiveLiteral(node) {
  if (!node) return { ok: false };
  if (node.type === 'Literal') return { ok: true, value: node.value };
  if (node.type === 'Identifier' && node.name === 'undefined') return { ok: true, value: undefined };
  if (node.type === 'UnaryExpression' && node.operator === '!' && node.argument?.type === 'Literal') {
    return { ok: true, value: !node.argument.value };
  }
  if (node.type === 'UnaryExpression' && (node.operator === '-' || node.operator === '+') &&
      node.argument?.type === 'Literal' && typeof node.argument.value === 'number') {
    return { ok: true, value: node.operator === '-' ? -node.argument.value : +node.argument.value };
  }
  return { ok: false };
}

function isStaticTruthy(node) {
  const lit = isPrimitiveLiteral(node);
  return lit.ok && Boolean(lit.value);
}

function collectImports(program) {
  const testBindings = new Set();     // local names referencing test/it/describe/suite/etc.
  const testNamespaces = new Set();   // local names referencing import * as nt from 'node:test'
  const assertBindings = new Set();   // local names referencing default/namespace node:assert
  const assertOkBindings = new Set(); // local names referencing named ok from node:assert
  const assertEqBindings = new Set(); // local names referencing named equal/strictEqual/etc.

  for (const stmt of program.body ?? []) {
    if (stmt.type !== 'ImportDeclaration') continue;
    const source = stmt.source?.value;
    if (source === 'node:test') {
      for (const spec of stmt.specifiers ?? []) {
        if (spec.type === 'ImportDefaultSpecifier') {
          testBindings.add(spec.local.name);
        } else if (spec.type === 'ImportNamespaceSpecifier') {
          testNamespaces.add(spec.local.name);
        } else if (spec.type === 'ImportSpecifier') {
          const imported = spec.imported.name ?? spec.imported.value;
          if (testRunnerNames.has(imported)) testBindings.add(spec.local.name);
        }
      }
    } else if (source === 'node:assert' || source === 'node:assert/strict') {
      for (const spec of stmt.specifiers ?? []) {
        if (spec.type === 'ImportDefaultSpecifier' || spec.type === 'ImportNamespaceSpecifier') {
          assertBindings.add(spec.local.name);
        } else if (spec.type === 'ImportSpecifier') {
          const imported = spec.imported.name ?? spec.imported.value;
          if (imported === 'ok') assertOkBindings.add(spec.local.name);
          else if (assertEqMethods.has(imported)) assertEqBindings.add(spec.local.name);
        }
      }
    }
  }
  return { testBindings, testNamespaces, assertBindings, assertOkBindings, assertEqBindings };
}

function isShadowed(name, scopes) {
  for (let i = scopes.length - 1; i >= 0; i--) {
    if (scopes[i].has(name)) return true;
  }
  return false;
}

function isTestCallee(node, bindings, scopes) {
  if (!node) return false;
  if (node.type === 'Identifier') {
    return bindings.testBindings.has(node.name) && !isShadowed(node.name, scopes);
  }
  if (node.type === 'MemberExpression' && node.object?.type === 'Identifier') {
    const prop = memberName(node);
    return bindings.testNamespaces.has(node.object.name) && !isShadowed(node.object.name, scopes) && testRunnerNames.has(prop);
  }
  return false;
}

function checkTestOptions(path, text, call, bindings, scopes) {
  if (!isTestCallee(call.callee, bindings, scopes)) return;
  const opts = call.arguments?.[1];
  if (opts?.type === 'ObjectExpression') {
    for (const prop of opts.properties ?? []) {
      if (prop.type !== 'Property' || prop.computed) continue;
      const key = prop.key?.type === 'Identifier' ? prop.key.name
        : prop.key?.type === 'Literal' ? prop.key.value : null;
      if (key === 'only' && isStaticTruthy(prop.value)) {
        fail(path, text, prop.start, 'focused Node test ({ only: true })');
      }
      if ((key === 'skip' || key === 'todo') && isStaticTruthy(prop.value)) {
        fail(path, text, prop.start, `unconditionally skipped Node test ({ ${key}: ${JSON.stringify(isPrimitiveLiteral(prop.value).value)} })`);
      }
    }
  }
  // Check unconditional t.skip(...) as the first statement of a test callback.
  const cb = call.arguments?.[call.arguments.length - 1];
  if (cb && (cb.type === 'ArrowFunctionExpression' || cb.type === 'FunctionExpression') &&
      cb.params?.length >= 1 && cb.params[0]?.type === 'Identifier' &&
      cb.body?.type === 'BlockStatement' && cb.body.body?.length > 0) {
    const ctxName = cb.params[0].name;
    const first = cb.body.body[0];
    if (first.type === 'ExpressionStatement' && first.expression?.type === 'CallExpression') {
      const inner = first.expression.callee;
      if (inner?.type === 'MemberExpression' && inner.object?.type === 'Identifier' &&
          inner.object.name === ctxName && memberName(inner) === 'skip') {
        fail(path, text, first.start, 'unconditionally skipped Node test (t.skip at entry)');
      }
    }
  }
}

export function checkTestQuality(path, text, program) {
  if (!/\.test\.[cm]?[jt]s$/i.test(path)) return;
  const bindings = collectImports(program);
  if (!bindings.testBindings.size && !bindings.testNamespaces.size &&
      !bindings.assertBindings.size && !bindings.assertOkBindings.size && !bindings.assertEqBindings.size) {
    return;
  }

  const scopes = [];

  function visit(node) {
    if (!node || typeof node !== 'object') return;
    if (Array.isArray(node)) {
      for (const item of node) visit(item);
      return;
    }

    let pushed = false;
    if (node.type === 'FunctionDeclaration' || node.type === 'FunctionExpression' || node.type === 'ArrowFunctionExpression') {
      const local = new Set();
      if (node.id?.type === 'Identifier') local.add(node.id.name);
      for (const p of node.params ?? []) collectPatternNames(p, local);
      scopes.push(local);
      pushed = true;
    } else if (node.type === 'CatchClause' && node.param) {
      const local = new Set();
      collectPatternNames(node.param, local);
      scopes.push(local);
      pushed = true;
    } else if (node.type === 'BlockStatement') {
      const local = new Set();
      for (const stmt of node.body ?? []) {
        if (stmt.type === 'VariableDeclaration') {
          for (const decl of stmt.declarations ?? []) collectPatternNames(decl.id, local);
        } else if (stmt.type === 'FunctionDeclaration' && stmt.id?.type === 'Identifier') {
          local.add(stmt.id.name);
        }
      }
      if (local.size) {
        scopes.push(local);
        pushed = true;
      }
    }

    if (node.type === 'CallExpression') {
      const callee = node.callee;
      // 1. Focused or unconditionally skipped calls: test.only(...), test.skip(...), test.todo(...)
      if (callee?.type === 'MemberExpression') {
        const prop = memberName(callee);
        if (focusMethods.has(prop) && isTestCallee(callee.object, bindings, scopes)) {
          const reason = prop === 'only' ? 'focused Node test' : `unconditionally skipped Node test (.${prop})`;
          fail(path, text, node.start, reason);
        }
        // 2. Trivially true assertions on assert binding: assert.ok(true), assert.equal(1, 1), etc.
        if (callee.object?.type === 'Identifier' && bindings.assertBindings.has(callee.object.name) &&
            !isShadowed(callee.object.name, scopes)) {
          if (prop === 'ok' && node.arguments?.length >= 1 && isStaticTruthy(node.arguments[0])) {
            fail(path, text, node.start, 'trivially true assertion (assert.ok on truthy literal)');
          }
          if (assertEqMethods.has(prop) && node.arguments?.length >= 2) {
            const a = isPrimitiveLiteral(node.arguments[0]);
            const b = isPrimitiveLiteral(node.arguments[1]);
            if (a.ok && b.ok && Object.is(a.value, b.value)) {
              fail(path, text, node.start, `trivially true assertion (assert.${prop} on identical literals)`);
            }
          }
        }
      } else if (callee?.type === 'Identifier' && !isShadowed(callee.name, scopes)) {
        // Bare assert(true), named ok(true), or named equal(1, 1).
        if ((bindings.assertBindings.has(callee.name) || bindings.assertOkBindings.has(callee.name)) &&
            node.arguments?.length >= 1 && isStaticTruthy(node.arguments[0])) {
          fail(path, text, node.start, `trivially true assertion (${callee.name} on truthy literal)`);
        }
        if (bindings.assertEqBindings.has(callee.name) && node.arguments?.length >= 2) {
          const a = isPrimitiveLiteral(node.arguments[0]);
          const b = isPrimitiveLiteral(node.arguments[1]);
          if (a.ok && b.ok && Object.is(a.value, b.value)) {
            fail(path, text, node.start, `trivially true assertion (${callee.name} on identical literals)`);
          }
        }
      }
      // 3. Options object { only: true }, { skip: true/'reason' }, { todo: ... } and entry t.skip().
      checkTestOptions(path, text, node, bindings, scopes);
    }

    for (const [key, child] of Object.entries(node)) {
      if (key === 'loc' || key === 'start' || key === 'end') continue;
      if (child && typeof child === 'object') visit(child);
    }

    if (pushed) scopes.pop();
  }

  visit(program);
}
