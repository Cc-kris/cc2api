import { spawnSync } from 'node:child_process'
import { readFileSync, readdirSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import ts from 'typescript'
import { parse } from 'vue/compiler-sfc'

const { values } = parseArgs({
  options: {
    root: { type: 'string' },
    baseline: { type: 'string' },
    'skip-vitest': { type: 'boolean' }
  }
})
const root = path.resolve(values.root ?? fileURLToPath(new URL('../', import.meta.url)))
const baselinePath = values.baseline ?? path.join(root, 'scripts/i18n-baseline.json')
const localeDir = path.join(root, 'src/i18n/locales')
const protectedEntry = /admin\.groups\.composite|CompositeRoutesEditor\.vue|compositeRouteValidation\.ts/
const categories = ['missingInZh', 'missingInEn', 'emptyValues', 'placeholderMismatches']
const failures = []

function readBaseline() {
  const baseline = JSON.parse(readFileSync(baselinePath, 'utf8'))
  const forbidden = JSON.stringify(baseline).match(protectedEntry)
  if (forbidden) throw new Error('baseline: protected T43 entry ' + forbidden[0])
  for (const name of categories) {
    const keys = baseline[name] ?? []
    if (!Array.isArray(keys) || keys.some(key => typeof key !== 'string')) {
      throw new Error('baseline: expected a list of keys for ' + name)
    }
  }
  for (const name of ['missingReferences', 'hardcodedChinese']) {
    const counts = baseline[name] ?? {}
    if (typeof counts !== 'object' || Array.isArray(counts) ||
        Object.values(counts).some(count => !Number.isSafeInteger(count) || count < 1)) {
      throw new Error('baseline: expected positive counts for ' + name)
    }
  }
  return baseline
}

function checkLayout() {
  const expected = ['de.ts', 'en.ts', 'fr.ts', 'ru.ts', 'zh.ts']
  const entries = readdirSync(localeDir, { withFileTypes: true })
  const files = entries.filter(entry => entry.isFile()).map(entry => entry.name).sort()
  const special = entries.filter(entry => !entry.isFile()).map(entry => entry.name)
  if (special.length || files.join() !== expected.join()) {
    throw new Error('locale layout: expected only ' + expected.join(', ') +
      ', found files [' + files.join(', ') + '], directories/special [' + special.join(', ') + ']')
  }
}

function parseMessages(locale) {
  const filename = path.join(localeDir, locale + '.ts')
  const source = ts.createSourceFile(filename, readFileSync(filename, 'utf8'), ts.ScriptTarget.Latest, true)
  function invalid(node, message) {
    const { line } = source.getLineAndCharacterOfPosition(node.getStart(source))
    throw new Error(locale + '.ts:' + (line + 1) + ' ' + message)
  }
  if (source.parseDiagnostics.length) {
    throw new Error(locale + '.ts: ' + source.parseDiagnostics[0].messageText)
  }
  const exports = source.statements.filter(node => ts.isExportAssignment(node) && !node.isExportEquals)
  if (exports.length !== 1 || !ts.isObjectLiteralExpression(exports[0].expression)) {
    throw new Error(locale + '.ts must default-export one object literal')
  }
  const leaves = new Map()
  const seen = new Set()
  function visit(node, key) {
    if (seen.has(key)) invalid(node, 'duplicate key ' + key)
    seen.add(key)
    if (ts.isObjectLiteralExpression(node)) {
      for (const property of node.properties) {
        if (!ts.isPropertyAssignment(property)) invalid(property, 'unsupported object member at ' + key)
        const name = property.name
        if (!ts.isIdentifier(name) && !ts.isStringLiteral(name) && !ts.isNumericLiteral(name)) {
          invalid(property, 'unsupported property name at ' + key)
        }
        visit(property.initializer, key ? key + '.' + name.text : name.text)
      }
    } else if (ts.isArrayLiteralExpression(node)) {
      node.elements.forEach((element, index) => visit(element, key + '.' + index))
    } else if (ts.isStringLiteralLike(node)) {
      leaves.set(key, node.text)
    } else {
      invalid(node, 'unsupported value at ' + key)
    }
  }
  visit(exports[0].expression, '')
  return leaves
}

function placeholders(message) {
  const names = new Set()
  for (const form of message.split('|')) {
    const unescaped = form.replace(/\{'[{}]'\}/g, '')
    for (const match of unescaped.matchAll(/\{[\w.-]+\}/g)) names.add(match[0])
  }
  return [...names].sort().join(' ')
}

function compareMessages(en, zh) {
  const emptyValues = []
  const placeholderMismatches = []
  for (const [locale, messages] of [['en', en], ['zh', zh]]) {
    for (const [key, value] of messages) {
      if (!value.trim()) emptyValues.push(locale + ':' + key)
    }
  }
  for (const [key, value] of en) {
    if (zh.has(key) && placeholders(value) !== placeholders(zh.get(key))) placeholderMismatches.push(key)
  }
  return {
    missingInZh: [...en.keys()].filter(key => !zh.has(key)),
    missingInEn: [...zh.keys()].filter(key => !en.has(key)),
    emptyValues,
    placeholderMismatches
  }
}

function* sourceFiles(directory) {
  for (const entry of readdirSync(path.join(root, directory), { withFileTypes: true })) {
    const filename = directory + '/' + entry.name
    if (entry.isDirectory()) {
      if (entry.name !== '__tests__' && filename !== 'src/i18n/locales') yield* sourceFiles(filename)
    } else if (entry.isFile() && /\.(vue|tsx?)$/.test(filename) && !/\.(spec|test)\.ts$/.test(filename)) {
      yield filename
    }
  }
}

function scanSources(en, zh) {
  const missingReferences = {}
  const hardcodedChinese = {}
  for (const filename of sourceFiles('src')) {
    const contents = readFileSync(path.join(root, filename), 'utf8')
    const groupsView = filename === 'src/views/admin/GroupsView.vue'
    const checkChinese = (text, protectedRegion) => {
      if (!/[一-鿿]/.test(text)) return
      if (protectedRegion) failures.push('hardcodedChinese: ' + filename + ' composite route: ' + text.trim())
      hardcodedChinese[filename] = (hardcodedChinese[filename] ?? 0) + 1
    }

    const scanCode = (code, protectedRegion = false) => {
      const kind = filename.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
      const source = ts.createSourceFile(filename, code, ts.ScriptTarget.Latest, true, kind)
      const scanner = ts.createScanner(ts.ScriptTarget.Latest, true, ts.LanguageVariant.Standard, code)
      function visit(node, inRoute) {
        if (groupsView && (ts.isFunctionDeclaration(node) || ts.isVariableDeclaration(node))) {
          inRoute ||= /composite/i.test(node.name?.getText(source) ?? '')
        }
        if (ts.isCallExpression(node)) {
          const callee = ts.isPropertyAccessExpression(node.expression) ? node.expression.name : node.expression
          const key = node.arguments[0]
          if (ts.isIdentifier(callee) && ['t', '$t'].includes(callee.text) && key &&
              ts.isStringLiteralLike(key) && key.text.includes('.') && (!en.has(key.text) || !zh.has(key.text))) {
            const id = filename + ':' + key.text
            missingReferences[id] = (missingReferences[id] ?? 0) + 1
          }
          if (groupsView && /admin\.groups\.composite/.test(node.arguments[0]?.text ?? '')) inRoute = true
        }
        // AST boundaries keep comments and regexes out, including inside nested template substitutions.
        if (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) {
          scanner.setTextPos(node.getStart(source))
          scanner.scan()
          if (ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) scanner.reScanTemplateToken(false)
          checkChinese(scanner.getTokenValue(), inRoute)
        }
        ts.forEachChild(node, child => visit(child, inRoute))
      }
      visit(source, protectedRegion)
    }

    if (!filename.endsWith('.vue')) {
      scanCode(contents)
      continue
    }
    const { descriptor, errors } = parse(contents, { filename })
    if (errors.length) throw new Error(filename + ': ' + errors[0])
    for (const block of [descriptor.script, descriptor.scriptSetup]) {
      if (block) scanCode(block.content)
    }
    // The SFC AST preserves nested slots and directive expressions. Comment nodes are skipped.
    const visitTemplate = (node, inRoute) => {
      if (node.type === 1) { // element
        inRoute ||= groupsView && (/composite/i.test(node.tag) ||
          node.props.some(prop => /composite/i.test(prop.loc.source)))
        for (const prop of node.props) {
          if (prop.value) checkChinese(prop.value.content, inRoute)
          if (prop.exp) scanCode(prop.exp.content, inRoute)
        }
      } else if (node.type === 2) { // text
        checkChinese(node.content, inRoute)
      } else if (node.type === 5) { // interpolation
        scanCode(node.content.content, inRoute)
      }
      for (const child of node.children ?? []) visitTemplate(child, inRoute)
    }
    if (descriptor.template?.ast) visitTemplate(descriptor.template.ast, false)
  }
  return { missingReferences, hardcodedChinese }
}

function run() {
  const baseline = readBaseline()
  checkLayout()
  const en = parseMessages('en')
  const zh = parseMessages('zh')
  const parity = compareMessages(en, zh)
  const sources = scanSources(en, zh)
  for (const [name, keys] of Object.entries(parity)) {
    const allowed = new Set(baseline[name])
    for (const key of keys) {
      if (!allowed.has(key)) failures.push(name + ': ' + key)
    }
  }
  for (const [name, counts] of Object.entries(sources)) {
    for (const [key, count] of Object.entries(counts)) {
      const max = baseline[name]?.[key] ?? 0
      if (count > max) failures.push(name + ': ' + key + ' (' + count + ' > ' + max + ')')
    }
  }
  if (!values['skip-vitest']) {
    const result = spawnSync('pnpm', [
      'exec', 'vitest', 'run', '--cache=false',
      'src/i18n/__tests__/userLocaleParity.spec.ts',
      'src/i18n/__tests__/localesMessageCompile.spec.ts'
    ], { cwd: root, stdio: 'inherit' })
    if (result.status !== 0) failures.push('Vitest parity/compile failed: ' + (result.error?.message ?? result.status))
  }
}

try {
  run()
} catch (error) {
  failures.push(error.message)
}
if (failures.length) {
  for (const message of failures) console.error(message)
  process.exitCode = 1
} else {
  console.log('i18n checks passed')
}
