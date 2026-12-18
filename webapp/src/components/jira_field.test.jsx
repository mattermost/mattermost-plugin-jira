// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {
    act,
    fireEvent,
    render,
    screen,
} from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import {InstanceType} from 'types/model';

import JiraField, {isFieldSupported} from './jira_field';

// The selector is connected to redux and fetches on mount, so it is replaced
// with a stub that exposes the value it receives and the value it emits.
jest.mock('./data_selectors/jira_team_selector', () => ({
    __esModule: true,
    default: (props) => (
        <div>
            <span data-testid='selector-value'>{String(props.value)}</span>
            <button onClick={() => props.onChange('team-1')}>{'select'}</button>
            <button onClick={() => props.onChange('')}>{'clear'}</button>
        </div>
    ),
}));

describe('components/JiraField team field', () => {
    // The server reads the submitted Team field as m["id"], so renaming this
    // key breaks issue creation.
    const teamField = {
        key: 'customfield_10800',
        name: 'Team',
        required: false,
        schema: {
            type: 'any',
            custom: 'com.atlassian.jira.plugin.system.customfieldtypes:atlassian-team',
        },
    };

    const baseProps = {
        id: 'customfield_10800',
        instanceID: 'https://something.atlassian.net',
        field: teamField,
        projectKey: 'KT',
        issueMetadata: {projects: []},
        addValidate: jest.fn(),
        removeValidate: jest.fn(),
    };

    beforeEach(() => {
        jest.clearAllMocks();
    });

    const renderField = (props = {}) => {
        const onChange = jest.fn();
        render(
            <JiraField
                {...baseProps}
                onChange={onChange}
                {...props}
            />,
        );

        return onChange;
    };

    test('should submit the selected team as an object keyed by id', () => {
        const onChange = renderField();

        fireEvent.click(screen.getByText('select'));

        expect(onChange).toHaveBeenCalledWith('customfield_10800', {id: 'team-1'});
    });

    test('should clear the team field when the selection is removed', () => {
        const onChange = renderField();

        fireEvent.click(screen.getByText('clear'));

        expect(onChange).toHaveBeenCalledWith('customfield_10800', null);
    });

    test('should unwrap a saved team value back into the selector', () => {
        renderField({value: {id: 'team-1'}});

        expect(screen.getByTestId('selector-value').textContent).toEqual('team-1');
    });
});

describe('components/JiraField cascading select field', () => {
    const cascadingField = {
        key: 'customfield_10074',
        name: 'Component',
        required: true,
        schema: {
            type: 'option-with-child',
            custom: 'com.atlassian.jira.plugin.system.customfieldtypes:cascadingselect',
        },
        allowedValues: [
            {
                id: '100',
                value: 'Hardware',
                children: [
                    {id: '101', value: 'CPU'},
                    {id: '102', value: 'Memory'},
                ],
            },
            {
                id: '200',
                value: 'Software',
                children: [{id: '201', value: 'Kernel'}],
            },
            {id: '300', value: 'Other'},
        ],
    };

    const parentName = /^Component\s*\*?$/;
    const childName = /^Component \(child\)/;

    const renderField = (props = {}) => {
        const onChange = jest.fn();
        const validators = [];
        const utils = render(
            <JiraField
                id='customfield_10074'
                instanceID='https://jira.example.com'
                field={cascadingField}
                projectKey='KT'
                issueMetadata={{projects: []}}
                addValidate={(isValid) => validators.push(isValid)}
                removeValidate={(isValid) => validators.splice(validators.indexOf(isValid), 1)}
                onChange={onChange}
                {...props}
            />,
        );

        const validate = () => {
            let valid = true;
            act(() => {
                validators.forEach((isValid) => {
                    valid = isValid() && valid;
                });
            });
            return valid;
        };

        return {onChange, validate, ...utils};
    };

    test('should submit the parent alone when a parent is picked', async () => {
        const {onChange} = renderField();

        await userEvent.click(screen.getByRole('combobox', {name: parentName}));
        await userEvent.click(await screen.findByRole('option', {name: 'Hardware'}));

        expect(onChange).toHaveBeenCalledWith('customfield_10074', {id: '100'});
    });

    test('should only list children of the selected parent', async () => {
        renderField({value: {id: '200'}});

        await userEvent.click(screen.getByRole('combobox', {name: childName}));

        expect((await screen.findAllByRole('option')).map((o) => o.textContent)).toEqual(['Kernel']);
    });

    test('should submit the parent and child together when a child is picked', async () => {
        const {onChange} = renderField({value: {id: '100'}});

        await userEvent.click(screen.getByRole('combobox', {name: childName}));
        await userEvent.click(await screen.findByRole('option', {name: 'Memory'}));

        expect(onChange).toHaveBeenCalledWith('customfield_10074', {id: '100', child: {id: '102'}});
    });

    test('should hide the child select until a parent with children is selected', () => {
        const {rerender} = renderField();
        expect(screen.queryByRole('combobox', {name: childName})).not.toBeInTheDocument();

        rerender(
            <JiraField
                id='customfield_10074'
                instanceID='https://jira.example.com'
                field={cascadingField}
                projectKey='KT'
                issueMetadata={{projects: []}}
                addValidate={jest.fn()}
                removeValidate={jest.fn()}
                onChange={jest.fn()}
                value={{id: '300'}}
            />,
        );
        expect(screen.queryByRole('combobox', {name: childName})).not.toBeInTheDocument();
    });

    test('should block a required field with a parent but no child on Jira Server', () => {
        const {validate} = renderField({value: {id: '100'}, instanceType: InstanceType.SERVER});

        expect(validate()).toBe(false);
    });

    test('should pass a required field with both parent and child on Jira Server', () => {
        const {validate} = renderField({value: {id: '100', child: {id: '101'}}, instanceType: InstanceType.SERVER});

        expect(validate()).toBe(true);
    });

    test('should pass a required field with only a parent on Jira Cloud', () => {
        const {validate} = renderField({value: {id: '100'}, instanceType: InstanceType.CLOUD});

        expect(validate()).toBe(true);
    });
});

describe('isFieldSupported', () => {
    test('should not support a cascading field without allowed values', () => {
        expect(isFieldSupported({
            name: 'Component',
            required: true,
            schema: {type: 'option-with-child'},
            allowedValues: [],
        })).toBe(false);
    });
});
