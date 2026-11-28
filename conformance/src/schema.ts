// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { readFileSync } from "node:fs";
import type { AnySchema, ErrorObject, ValidateFunction } from "ajv";
import Ajv from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import { parse } from "yaml";

export type Target = "openbase" | "browserbase";
type Schema =
  | boolean
  | {
      $ref?: string;
      type?: string;
      format?: string;
      nullable?: boolean;
      enum?: unknown[];
      properties?: Record<string, Schema>;
      additionalProperties?: Schema;
      items?: Schema;
      allOf?: Schema[];
      anyOf?: Schema[];
      oneOf?: Schema[];
    };
type ResponseSpec = { content?: Record<string, { schema: Schema }> };
type Operation = { responses: Record<string, ResponseSpec> };
export type Spec = {
  paths: Record<string, Record<string, Operation>>;
  components: { schemas: Record<string, Schema> };
};

export const readSpec = (): Spec =>
  parse(
    readFileSync(
      new URL("../../spec/browserbase/openapi.yaml", import.meta.url),
      "utf8",
    ),
  );

export const operationEntries = (spec: Spec): [string, Operation][] =>
  Object.entries(spec.paths).flatMap(([path, item]) =>
    Object.entries(item)
      .filter(([method]) =>
        /^(get|put|post|delete|options|head|patch|trace)$/.test(method),
      )
      .map(([method, operation]): [string, Operation] => [
        `${method.toUpperCase()} ${path}`,
        operation,
      ]),
  );

const json = (schema: Schema) => ({
  content: { "application/json": { schema } },
});
const binary = { type: "string", format: "binary" } satisfies Schema;
const object = (properties: Record<string, Schema>) => ({
  type: "object",
  properties,
  required: Object.keys(properties),
});
const integer = { type: "integer" } satisfies Schema;
const string = { type: "string" } satisfies Schema;
const errorResponse = json(
  object({ statusCode: integer, error: string, message: string }),
);

// SDK 2.28.0 supplies these three operations outside the published reference.
export const sdkOperations: Record<string, Operation> = {
  "GET /v1/sessions/{id}/recording": {
    responses: {
      200: json({
        type: "array",
        items: object({
          sessionId: string,
          timestamp: { type: "number" },
          type: { type: "number" },
          data: { type: "object", additionalProperties: true },
        }),
      }),
    },
  },
  "GET /v1/sessions/{id}/downloads": {
    responses: { 200: { content: { "application/zip": { schema: binary } } } },
  },
  "PUT /v1/contexts/{id}": {
    responses: {
      200: json(
        object({
          id: string,
          cipherAlgorithm: string,
          initializationVectorSize: integer,
          publicKey: string,
          uploadUrl: string,
        }),
      ),
    },
  },
};

export const escapePath = (key: string) =>
  key.replaceAll("~", "~0").replaceAll("/", "~1").replaceAll("*", "~2");

function normalize(
  schema: Schema,
  spec: Spec,
  close: boolean,
  closeHere = close,
): AnySchema {
  if (typeof schema === "boolean") return schema;
  const {
    $ref,
    nullable,
    allOf,
    anyOf,
    oneOf,
    items,
    properties,
    additionalProperties,
    ...keywords
  } = schema;
  if ($ref) {
    const prefix = "#/components/schemas/";
    const name = $ref.slice(prefix.length);
    if (
      !$ref.startsWith(prefix) ||
      !Object.hasOwn(spec.components.schemas, name)
    ) {
      throw new Error(`Unsupported OpenAPI schema reference ${$ref}`);
    }
    return normalize(spec.components.schemas[name], spec, close, closeHere);
  }

  const result: Record<string, unknown> = { ...keywords };
  if (properties)
    result.properties = Object.fromEntries(
      Object.entries(properties).map(([key, sub]) => [
        key,
        normalize(sub, spec, close),
      ]),
    );
  if (items !== undefined) result.items = normalize(items, spec, close);
  // Close at the composition boundary, where fields contributed by every
  // successful branch have been evaluated.
  if (allOf)
    result.allOf = allOf.map((sub) => normalize(sub, spec, close, false));
  if (anyOf)
    result.anyOf = anyOf.map((sub) => normalize(sub, spec, close, false));
  if (oneOf)
    result.oneOf = oneOf.map((sub) => normalize(sub, spec, close, false));
  if (additionalProperties !== undefined && additionalProperties !== false) {
    result.additionalProperties = normalize(additionalProperties, spec, close);
  }
  if (
    closeHere &&
    (schema.type === "object" || allOf || anyOf || oneOf || properties)
  ) {
    result.unevaluatedProperties = false;
  }
  if (nullable && (!schema.enum || schema.enum.includes(null))) {
    return { anyOf: [result, { type: "null" }] };
  }
  return result;
}

type Validation = { errors: string[]; extras: string[] };
export function createValidator(spec: Spec) {
  const operations = new Map([
    ...Object.entries(sdkOperations),
    ...operationEntries(spec),
  ]);
  const ajv = new Ajv({ allErrors: true, strict: false, ownProperties: true });
  addFormats(ajv);
  ajv.addFormat("uint8", {
    type: "number",
    validate: (n: number) => Number.isInteger(n) && n >= 0 && n <= 255,
  });
  const compiled = new WeakMap<object, [ValidateFunction, ValidateFunction]>();
  const describe = (error: ErrorObject) => {
    const path = error.instancePath || "/";
    return error.keyword === "required"
      ? `${path} ${error.params.missingProperty} required`
      : `${path} ${error.keyword}`;
  };

  return (
    operation: string,
    status: number,
    media: string,
    body: unknown,
    target: Target,
  ): Validation => {
    const endpoint = operations.get(operation);
    if (!endpoint) return { errors: ["Unrecognized operation"], extras: [] };
    const response =
      endpoint.responses[status] ??
      endpoint.responses.default ??
      (status >= 400 && status < 600 ? errorResponse : undefined);
    if (!response)
      return {
        errors: [`HTTP ${status} has no published or SDK response`],
        extras: [],
      };
    if (!response.content)
      return {
        errors: body === undefined ? [] : ["Expected an empty response"],
        extras: [],
      };
    const declared = response.content[media];
    if (!declared)
      return { errors: ["Unexpected response content type"], extras: [] };
    const schema = declared.schema;
    if (typeof schema !== "boolean" && schema.format === "binary") {
      return {
        errors:
          body instanceof Uint8Array ? [] : ["Expected a binary response"],
        extras: [],
      };
    }
    let validators =
      typeof schema === "boolean" ? undefined : compiled.get(schema);
    if (!validators) {
      validators = [
        ajv.compile(normalize(schema, spec, false)),
        ajv.compile(normalize(schema, spec, true)),
      ];
      if (typeof schema !== "boolean") compiled.set(schema, validators);
    }
    const [validate, audit] = validators;
    validate(body);
    const errors = (validate.errors ?? []).map(describe);
    audit(body);
    const extras = [
      ...new Set(
        (audit.errors ?? [])
          .filter((error) => error.keyword === "unevaluatedProperties")
          .map(
            (error) =>
              `${error.instancePath}/${escapePath(error.params.unevaluatedProperty)}`,
          ),
      ),
    ].sort();
    if (target === "openbase")
      errors.push(...extras.map((path) => `${path} additional property`));
    if (
      status >= 400 &&
      typeof body === "object" &&
      body !== null &&
      "statusCode" in body &&
      body.statusCode !== status
    ) {
      errors.push("/statusCode does not match HTTP status");
    }
    return { errors, extras };
  };
}
