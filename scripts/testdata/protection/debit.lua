-- Fixture-only candidate transaction, not the future production policy.
-- KEYS: readiness, operation, sorted canonical domain buckets.
-- ARGV: readiness generation, immutable semantic digest, limit, TTL seconds.
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return redis.error_reply('NOTREADY generation')
end
local prior = redis.call('GET', KEYS[2])
if prior then
  if prior ~= ARGV[2] then return redis.error_reply('CONFLICT operation') end
  return 'replay'
end
for i = 3, #KEYS do
  if tonumber(redis.call('GET', KEYS[i]) or '0') >= tonumber(ARGV[3]) then
    return redis.error_reply('LIMIT domain')
  end
end
for i = 3, #KEYS do
  redis.call('INCRBY', KEYS[i], 1)
  redis.call('EXPIRE', KEYS[i], ARGV[4])
end
redis.call('SET', KEYS[2], ARGV[2], 'EX', ARGV[4])
return 'debit'
