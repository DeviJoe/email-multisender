UPDATE accounts AS account
SET role_name = CASE WHEN old.can_write THEN 'operator' ELSE 'viewer' END
FROM account_roles AS old
WHERE account.role_name = old.name AND NOT old.system_role;

WITH mapped AS (
    SELECT p.provider,
           jsonb_agg(
               CASE WHEN NOT old.system_role THEN
                   jsonb_set(rule.value, '{role}', to_jsonb(CASE WHEN old.can_write THEN 'operator'::text ELSE 'viewer'::text END))
               ELSE rule.value END
               ORDER BY rule.ordinal
           ) AS rules
    FROM auth_providers AS p
    CROSS JOIN LATERAL jsonb_array_elements(
        CASE WHEN jsonb_typeof(p.config->'Roles') = 'array' THEN p.config->'Roles' ELSE '[]'::jsonb END
    ) WITH ORDINALITY AS rule(value, ordinal)
    LEFT JOIN account_roles AS old ON old.name = rule.value->>'role'
    GROUP BY p.provider
    HAVING bool_or(NOT old.system_role)
)
UPDATE auth_providers AS p
SET config = jsonb_set(p.config, '{Roles}', mapped.rules)
FROM mapped
WHERE p.provider = mapped.provider;

DELETE FROM account_roles WHERE NOT system_role;

ALTER TABLE account_roles ADD CONSTRAINT account_roles_builtin_check
    CHECK (name IN ('admin', 'operator', 'viewer') AND system_role AND can_write = (name <> 'viewer'));
