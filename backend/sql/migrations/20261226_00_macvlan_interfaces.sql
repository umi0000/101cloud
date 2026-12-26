ALTER TABLE node_network_bindings
 ADD COLUMN host_interface VARCHAR(15) CHARACTER SET ascii COLLATE ascii_bin NULL AFTER parent_interface,
 ADD COLUMN create_task_id BIGINT UNSIGNED NULL,
 ADD CONSTRAINT fk_binding_create_task FOREIGN KEY (create_task_id) REFERENCES tasks(id),
 ADD CONSTRAINT ck_binding_host_interface CHECK (host_interface IS NULL OR (mode='macvlan' AND CHAR_LENGTH(host_interface)>0 AND host_interface<>parent_interface)),
 ADD CONSTRAINT ck_binding_create_task CHECK (create_task_id IS NULL OR (mode='macvlan' AND incus_network_name IS NOT NULL));
