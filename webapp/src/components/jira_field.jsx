// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import PropTypes from 'prop-types';

import './jira_field.scss';

import SelectSetting from 'components/select_setting';
import Input from 'components/input';
import {isTeamField} from 'utils/jira_issue_metadata';

import {InstanceType, JiraFieldCustomTypeEnums} from 'types/model';

import JiraEpicSelector from './data_selectors/jira_epic_selector';
import JiraAutoCompleteSelector from './data_selectors/jira_autocomplete_selector';
import JiraUserSelector from './data_selectors/jira_user_selector';
import JiraTeamSelector from './data_selectors/jira_team_selector';
import JiraSprintSelector from './data_selectors/jira_sprint_selector';

export default class JiraField extends React.Component {
    static propTypes = {
        id: PropTypes.string.isRequired,
        instanceID: PropTypes.string.isRequired,
        instanceType: PropTypes.string,
        field: PropTypes.object.isRequired,
        projectKey: PropTypes.string.isRequired,
        issueMetadata: PropTypes.object.isRequired,
        obeyRequired: PropTypes.bool,
        onChange: PropTypes.func.isRequired,
        value: PropTypes.any,
        isFilter: PropTypes.bool,
        addValidate: PropTypes.func.isRequired,
        removeValidate: PropTypes.func.isRequired,
    };

    static defaultProps = {
        obeyRequired: true,
    };

    render() {
        const field = this.props.field;

        if (field.schema.system === 'description') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='textarea'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        // detect if JIRA multiline textarea, and set for JiraField component
        if (field.schema.custom === 'com.atlassian.jira.plugin.system.customfieldtypes:textarea') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='textarea'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        const selectProps = {
            instanceID: this.props.instanceID,
            addValidate: this.props.addValidate,
            removeValidate: this.props.removeValidate,
            label: field.name,
            required: this.props.obeyRequired && field.required,
            hideRequiredStar: false,
            resetInvalidOnChange: true,
            placeholder: '',
            isClearable: true,
        };

        if (field.schema.custom === 'com.pyxis.greenhopper.jira:gh-epic-link') {
            return (
                <JiraEpicSelector
                    {...selectProps}
                    issueMetadata={this.props.issueMetadata}
                    onChange={(value) => {
                        this.props.onChange(this.props.id, value);
                    }}
                    value={this.props.value}
                    isMulti={false}
                />
            );
        }

        if (field.schema.custom === JiraFieldCustomTypeEnums.SPRINT) {
            const sprintValue = typeof this.props.value === 'number' ? String(this.props.value) : (this.props.value || '');
            return (
                <JiraSprintSelector
                    {...selectProps}
                    projectKey={this.props.projectKey}
                    onChange={(selected) => {
                        if (selected) {
                            this.props.onChange(this.props.id, Number(selected));
                        } else {
                            this.props.onChange(this.props.id, null);
                        }
                    }}
                    value={sprintValue}
                    isMulti={false}
                />
            );
        }

        if (field.schema.system === 'labels' || field.schema.custom === 'com.atlassian.jira.plugin.system.customfieldtypes:labels') {
            return (
                <JiraAutoCompleteSelector
                    {...selectProps}
                    fieldName={field.name}
                    onChange={(value) => {
                        this.props.onChange(this.props.id, value);
                    }}
                    value={this.props.value || []}
                    isMulti={field.schema.type === 'array'}
                />
            );
        }

        if (field.schema.type === 'user') {
            return (
                <JiraUserSelector
                    {...selectProps}
                    projectKey={this.props.projectKey}
                    fieldName={field.name}
                    onChange={(value) => {
                        this.props.onChange(this.props.id, value);
                    }}
                    value={this.props.value}
                    isMulti={false}
                />
            );
        }

        if (isTeamField(field)) {
            const teamValue = this.props.value && this.props.value.id ? this.props.value.id : (this.props.value || '');
            return (
                <JiraTeamSelector
                    {...selectProps}
                    fieldName={field.name}
                    onChange={(selected) => {
                        if (selected) {
                            this.props.onChange(this.props.id, {id: selected});
                        } else {
                            this.props.onChange(this.props.id, null);
                        }
                    }}
                    value={teamValue}
                    isMulti={false}
                />
            );
        }

        if (field.schema.type === 'string') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='input'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        if (field.schema.type === 'number' || field.schema.type === 'float') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='number'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        if (field.schema.type === 'date') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='date'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        if (field.schema.type === 'datetime') {
            return (
                <Input
                    id={this.props.id}
                    label={field.name}
                    type='datetime-local'
                    onChange={this.props.onChange}
                    required={this.props.obeyRequired && field.required}
                    value={this.props.value}
                    addValidate={this.props.addValidate}
                    removeValidate={this.props.removeValidate}
                />
            );
        }

        if (isCascadingField(field) && field.allowedValues && field.allowedValues.length) {
            return this.renderCascadingSelect(selectProps);
        }

        if (field.allowedValues && field.allowedValues.length) {
            const options = field.allowedValues.map((allowedValue) => {
                const label = allowedValue.name ? allowedValue.name : allowedValue.value;
                const leadingVisual = allowedValue.iconUrl ? (
                    <img
                        className='jira-field__option-icon'
                        src={allowedValue.iconUrl}
                        alt=''
                    />
                ) : null;
                return {value: allowedValue.id, label, leadingVisual};
            });

            if (field.schema.type === 'array') {
                let selectedOptions = [];
                if (this.props.value) {
                    const values = this.props.value.map((v) => v.id);
                    selectedOptions = options.filter((opt) => values.includes(opt.value));
                }

                const onChange = (id, val) => {
                    const newValue = val ? val.map((v) => ({id: v})) : [];
                    this.props.onChange(id, newValue);
                };

                return (
                    <SelectSetting
                        {...selectProps}
                        name={this.props.id}
                        options={options}
                        onChange={onChange}
                        isMulti={true}
                        value={selectedOptions}
                    />
                );
            }
            return (
                <SelectSetting
                    {...selectProps}
                    name={this.props.id}
                    options={options}
                    onChange={(id, val) => this.props.onChange(id, {id: val})}
                    isMulti={false}
                    value={options.find((option) => option.value === (this.props.value && this.props.value.id))}
                />
            );
        }
        return null;
    }

    renderCascadingSelect(selectProps) {
        const {field, id, value} = this.props;
        const toOption = (allowedValue) => ({value: allowedValue.id, label: allowedValue.value || allowedValue.name});

        const parentOptions = field.allowedValues.map(toOption);
        const parentID = value && value.id;
        const selectedParent = field.allowedValues.find((allowedValue) => allowedValue.id === parentID);
        const childOptions = (selectedParent && selectedParent.children ? selectedParent.children : []).map(toOption);
        const childID = value && value.child && value.child.id;

        const onParentChange = (name, val) => this.props.onChange(id, {id: val});
        const onChildChange = (name, val) => {
            this.props.onChange(id, val ? {id: parentID, child: {id: val}} : {id: parentID});
        };

        return (
            <>
                <SelectSetting
                    {...selectProps}
                    name={id}
                    options={parentOptions}
                    onChange={onParentChange}
                    isMulti={false}
                    value={parentOptions.find((option) => option.value === parentID)}
                />
                {childOptions.length > 0 && (
                    <SelectSetting
                        {...selectProps}
                        key={parentID}
                        name={`${id}-child`}
                        label={`${field.name} (child)`}
                        required={selectProps.required && this.props.instanceType === InstanceType.SERVER}
                        options={childOptions}
                        onChange={onChildChange}
                        isMulti={false}
                        value={childOptions.find((option) => option.value === childID)}
                    />
                )}
            </>
        );
    }
}

function isCascadingField(field) {
    return field.schema.custom === JiraFieldCustomTypeEnums.CASCADING_SELECT || field.schema.type === 'option-with-child';
}

export function isFieldSupported(field) {
    if (!field || !field.schema) {
        return false;
    }

    if (field.schema.system === 'description') {
        return true;
    }

    if (field.schema.custom === 'com.atlassian.jira.plugin.system.customfieldtypes:textarea') {
        return true;
    }

    if (field.schema.custom === 'com.pyxis.greenhopper.jira:gh-epic-link') {
        return true;
    }

    if (field.schema.custom === JiraFieldCustomTypeEnums.SPRINT) {
        return true;
    }

    if (field.schema.system === 'labels' || field.schema.custom === 'com.atlassian.jira.plugin.system.customfieldtypes:labels') {
        return true;
    }

    if (field.schema.type === 'user') {
        return true;
    }

    if (isTeamField(field)) {
        return true;
    }

    if (field.schema.type === 'string' ||
        field.schema.type === 'number' ||
        field.schema.type === 'float' ||
        field.schema.type === 'date' ||
        field.schema.type === 'datetime') {
        return true;
    }

    if (field.allowedValues && field.allowedValues.length) {
        return true;
    }

    return false;
}
