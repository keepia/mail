-- Deliberately fixture-only. X-Fixture-* are harness inputs, NOT trusted mail
-- headers or the future authenticated edge operation metadata interface.
local http = require "rspamd_http"
local hash = require "rspamd_cryptobox_hash"
local ucl = require "ucl"
local cfg = rspamd_config:get_all_opt('fixture') or {}
local logger = require "rspamd_logger"
rspamd_config:add_on_load(function(_, _, worker)
  logger.infox(rspamd_config, 'fixture generation loaded: %s', cfg.generation or 'missing')
end)

rspamd_config:register_symbol({
  name = 'FIXTURE_GENERATION', type = 'prefilter', priority = 10,
  callback = function(task)
    task:insert_result('FIXTURE_GENERATION', 0, cfg.generation or 'missing')
  end
})

rspamd_config:register_symbol({
  name = 'FIXTURE_COMPLETION', type = 'idempotent', flags = 'empty,ignore_passthrough',
  callback = function(task)
    local case = task:get_header('X-Fixture-Case') or 'clean'
    if case:match('^coverage%-') then
      local digest = hash.create_specific('sha256', task:get_content():str()):hex()
      local function incomplete()
        task:set_pre_result('soft reject', 'fixture required scan incomplete', 'fixture')
      end
      local scheduled = http.request({task = task, url = 'http://127.0.0.1:17444/coverage',
        body = task:get_content():str(), timeout = 2.0, callback = function(err, status, body)
          if err or status ~= 200 or not body or #body > 4096 then incomplete(); return end
          local parser = ucl.parser()
          if not parser:parse_string(body) then incomplete(); return end
          local receipt = parser:get_object()
          if type(receipt) ~= 'table' or receipt.version ~= 1 or receipt.digest ~= digest
              or receipt.complete ~= true then incomplete() end
        end})
      if not scheduled then incomplete() end
      return
    end
    if case == 'reject' then
      task:set_pre_result('reject', 'fixture reject', 'fixture')
      return
    end
    if case == 'native-quarantine' then
      task:set_pre_result('quarantine', 'fixture native quarantine', 'fixture')
      return
    end
    if case == 'stock-precedence-fail' then
      task:set_pre_result('discard', 'fixture competing unsafe discard', 'fixture')
      return
    end
    if case:match('^stock%-') or case == 'clean' then return end
    if case == 'mixed' then
      task:set_pre_result('soft reject', 'fixture mixed recipients', 'fixture')
      return
    end
    local content = task:get_content():str()
    local operation = task:get_header('X-Fixture-Operation') or ''
    local digest = hash.create_specific('sha256', content):hex()
    local function defer()
      task:set_pre_result('soft reject', 'fixture no committed receipt', 'fixture')
    end
    local scheduled = http.request({task = task, url = 'http://127.0.0.1:17443/intake',
      body = content, timeout = cfg.receipt_timeout or 1.0, callback = function(err, status, body)
        if err or status ~= 200 or not body or #body > 4096 then defer(); return end
        local parser = ucl.parser()
        if not parser:parse_string(body) then defer(); return end
        local receipt = parser:get_object()
        if type(receipt) ~= 'table' or receipt.version ~= 1 or receipt.operation ~= operation
            or receipt.digest ~= digest or type(receipt.receipt) ~= 'string'
            or #receipt.receipt ~= 64 then defer(); return end
        task:set_pre_result('discard', 'fixture committed receipt', 'fixture')
      end})
    if not scheduled then defer() end
  end
})
