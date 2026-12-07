-- Rows the pinned installer created in the same fresh install
-- (legacy_schema_215.sql), dumped with
--   pg_dump -U mantis_ci -d bugtracker --data-only --column-inserts --no-owner --no-privileges
-- limited to the database_version row, the project 0 category General and
-- the installer and CI accounts (synthetic, disposable).
INSERT INTO public.mantis_category_table (id, project_id, user_id, name, status) VALUES (1, 0, 0, 'General', 1);
INSERT INTO public.mantis_config_table (config_id, project_id, user_id, access_reqd, type, value) VALUES ('database_version', 0, 0, 90, 1, '215');
INSERT INTO public.mantis_user_table (id, username, realname, email, password, enabled, protected, access_level, login_count, lost_password_request_count, failed_login_count, cookie_string, last_visit, date_created) VALUES (1, 'administrator', '', 'root@localhost', '63a9f0ea7bb98050796b649e85481845', true, false, 90, 3, 0, 0, 'e9d7bba5eabf557ac0bb13cfce024c3f26b7ac07c54cd5bc20cb96985419e74b', 1796675468, 1796675468);
INSERT INTO public.mantis_user_table (id, username, realname, email, password, enabled, protected, access_level, login_count, lost_password_request_count, failed_login_count, cookie_string, last_visit, date_created) VALUES (2, 'anonymous', 'Anonymous User', 'anonymous@localhost', 'e10adc3949ba59abbe56e057f20f883e', true, true, 10, 0, 0, 0, 'y0vBr9miboxx-5Odf2im2FXG6bOFn2SYEP2Q31yCDr_IbYRxjscIx5MvJFMWxU95', 1796675468, 1796675468);
INSERT INTO public.mantis_user_table (id, username, realname, email, password, enabled, protected, access_level, login_count, lost_password_request_count, failed_login_count, cookie_string, last_visit, date_created) VALUES (3, 'demo_reporter', 'Demo Reporter', 'reporter@example.invalid', '9e0667f97d9b8c2a2862241c3a9e615a', true, false, 25, 0, 0, 0, 'cb1adccb14b200f0474909ddab3d5dfeec5cd0edb8f56ee2cac8b49c27acb919', 1735689600, 1735689600);
