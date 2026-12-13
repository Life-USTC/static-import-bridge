CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE catalog_teach_course_substitute_pool_list (id INTEGER, payload_json TEXT);
INSERT INTO catalog_teach_course_substitute_pool_list VALUES
 (7, '{"id":7,"originalCourses":[{"code":"B"},{"code":"A"}],"substituteCourses":[{"code":"A"},{"code":"C"}]}');
CREATE TABLE catalog_teach_course_group_endpoints (source_kind TEXT, source_id INTEGER, payload_json TEXT);
INSERT INTO catalog_teach_course_group_endpoints VALUES ('department',3,'[{"id":4,"name":"目录"}]');
CREATE TABLE catalog_teach_course_group_entries (source_kind TEXT, source_id INTEGER, route_key TEXT, route_position INTEGER, source_position INTEGER, name_cn TEXT, name_en TEXT);
INSERT INTO catalog_teach_course_group_entries VALUES ('department',3,'route/1',2,1,'课程组','Course group');
CREATE TABLE catalog_teach_course_group_members (source_kind TEXT, source_id INTEGER, course_code TEXT);
INSERT INTO catalog_teach_course_group_members VALUES ('department',3,'B'),('department',3,'A'),('department',3,'A');
CREATE TABLE catalog_teach_course_groups (source_kind TEXT, source_id INTEGER, group_path_json TEXT, group_position INTEGER, display_label_cn TEXT);
INSERT INTO catalog_teach_course_groups VALUES ('department',3,'["root","leaf"]',2,'路径');
CREATE TABLE catalog_teach_program_tree (id INTEGER, payload_json TEXT);
INSERT INTO catalog_teach_program_tree VALUES (1,'{"id":1,"children":[]}');
CREATE TABLE catalog_teach_program_info (program_id INTEGER, summary_json TEXT, payload_json TEXT);
INSERT INTO catalog_teach_program_info VALUES (11,'{"name":"培养方案"}','{"modules":[22]}');
CREATE TABLE catalog_teach_course_module_info (module_id INTEGER, payload_json TEXT);
INSERT INTO catalog_teach_course_module_info VALUES (22,'{"self":{"id":"22"},"name":"公共模块"}');
CREATE TABLE catalog_teach_program_courses (id INTEGER);
INSERT INTO catalog_teach_program_courses VALUES (1);
INSERT INTO metadata VALUES
 ('catalog_teach_course_substitute_pool_list_count','1'),
 ('catalog_teach_course_group_endpoints_count','1'),
 ('catalog_teach_course_group_entries_count','1'),
 ('catalog_teach_course_group_members_count','3'),
 ('catalog_teach_course_groups_count','1'),
 ('catalog_teach_program_info_count','1'),
 ('catalog_teach_course_module_info_count','1'),
 ('catalog_teach_program_courses_count','1');
