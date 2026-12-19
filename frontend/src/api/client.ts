import createClient from 'openapi-fetch'
import type { paths } from './schema'

// Typed from api/openapi.yaml: a path or a field that is not in the contract does not compile.
export const api = createClient<paths>({ baseUrl: '/' })
