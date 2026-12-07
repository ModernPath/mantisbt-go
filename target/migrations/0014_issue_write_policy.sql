-- SR-352 and SR-353: project-owned edit, assignment and workflow policy.
CREATE TABLE project_issue_write_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    update_threshold smallint NOT NULL DEFAULT 40 CHECK (update_threshold IN (10,25,40,55,70)),
    assign_threshold smallint CHECK (assign_threshold IN (10,25,40,55,70)),
    handle_threshold smallint NOT NULL DEFAULT 55 CHECK (handle_threshold IN (10,25,40,55,70)),
    readonly_status integer NOT NULL DEFAULT 80 CHECK (readonly_status > 0),
    readonly_override smallint NOT NULL DEFAULT 70 CHECK (readonly_override IN (10,25,40,55,70)),
    auto_assign boolean NOT NULL DEFAULT true,
    assigned_status integer NOT NULL DEFAULT 50 CHECK (assigned_status > 0),
    statuses jsonb CHECK (jsonb_typeof(statuses) = 'array'),
    priorities integer[],
    workflow jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(workflow) = 'object'),
    lifecycle jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(lifecycle) = 'object')
);

CREATE TRIGGER issue_write_guard_project_policy BEFORE INSERT OR UPDATE OR DELETE ON project_issue_write_policies
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
